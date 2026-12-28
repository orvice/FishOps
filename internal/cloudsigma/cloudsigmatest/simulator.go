package cloudsigmatest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

// WriteKind names one state-changing request the simulator understands.
type WriteKind string

const (
	WriteShutdown WriteKind = "shutdown"
	WriteStart    WriteKind = "start"
	WriteEdit     WriteKind = "edit"
)

// Fault changes how the simulator answers a write.
type Fault struct {
	// Status answers with this status instead of the documented one.
	Status int
	// Drop closes the connection without answering.
	Drop bool
	// Applied reports whether the write still takes effect.
	Applied bool
}

// Simulator is a stateful CloudSigma Clark double for one instance. It follows the
// documented behaviour that makes an address change hard:
//
//   - start and shutdown are acknowledged with 202 and complete later;
//   - a shutdown the guest does not honour returns the server to running;
//   - an edit of a running server answers 200 and ignores the NICs;
//   - an edit replaces the definition, so an omitted NIC or drive is gone;
//   - a dynamic address is chosen at boot and may be the same one again.
//
// Transitions advance with each server read, so tests need no real time.
type Simulator struct {
	*Server

	mu       sync.Mutex
	fixture  Fixture
	def      map[string]any
	status   string
	pending  []string
	runtime  string
	dynamic  []string
	owned    map[string]*ownedAddress
	faults   map[WriteKind][]Fault
	writes   []WriteKind
	guest    GuestBehaviour
	readFail int
}

type ownedAddress struct {
	id     string
	status string
	holder string
}

// GuestBehaviour is how the guest reacts to an ACPI shutdown.
type GuestBehaviour int

const (
	// GuestPowersOff shuts down within the signalling minute.
	GuestPowersOff GuestBehaviour = iota
	// GuestIgnores never shuts down; the server returns to running.
	GuestIgnores
	// GuestPowersOffLate returns to running first and powers off afterwards.
	GuestPowersOffLate
	// GuestFailsToBoot shuts down, and then never leaves starting.
	GuestFailsToBoot
)

// NewSimulator starts a simulator around the default fixture: a running instance
// with one dynamic address and only persistent storage.
func NewSimulator() *Simulator {
	fixture := DefaultFixture()
	fixture.SystemDriveOnly = true
	s := &Simulator{
		Server:  New(),
		fixture: fixture,
		status:  "running",
		runtime: fixture.DynamicIP,
		owned:   map[string]*ownedAddress{},
		faults:  map[WriteKind][]Fault{},
	}
	s.def = roundTrip(fixture.ServerDetail())
	s.def["cpu"], s.def["mem"], s.def["smp"] = json.Number("2000"), json.Number("2147483648"), json.Number("1")
	s.def["requirements"] = []any{}
	base := "servers/" + fixture.ServerUUID + "/"
	s.Handle(base, s.serveServer)
	s.Handle(base+"action/", s.serveAction)
	s.Handle("ips/detail/", s.serveIPs)
	s.HandleJSON("drives/"+fixture.SystemDriveUUID+"/", fixture.SystemDrive())
	return s
}

// Fixture returns the identifiers and planted secrets the simulator uses.
func (s *Simulator) Fixture() Fixture { return s.fixture }

// NextDynamic queues the addresses the next dynamic boots receive. An empty queue
// hands out the previous address again.
func (s *Simulator) NextDynamic(addresses ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dynamic = append(s.dynamic, addresses...)
}

// Own adds a subscribed address to the account. holder is the server uuid it is
// attached to, or empty.
func (s *Simulator) Own(ipv4, subscriptionID, status, holder string) {
	s.mu.Lock()
	s.owned[ipv4] = &ownedAddress{id: subscriptionID, status: status, holder: holder}
	s.mu.Unlock()
	s.Handle("subscriptions/"+subscriptionID+"/", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		current := s.owned[ipv4].status
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"id": jsonNumber(subscriptionID), "resource": "ip", "status": current, "auto_renew": true,
			"end_time": "2027-06-01T00:00:00+00:00", "subscribed_object": ipv4,
		})
	})
}

// SetSubscriptionStatus changes the status of an owned address's subscription.
func (s *Simulator) SetSubscriptionStatus(ipv4, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owned[ipv4].status = status
}

// Attach moves an owned address to another server.
func (s *Simulator) Attach(ipv4, holder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owned[ipv4].holder = holder
}

// UseStatic puts the running instance on an owned static address.
func (s *Simulator) UseStatic(ipv4 string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publicNIC()["ip_v4_conf"] = map[string]any{"conf": "static", "ip": ipv4}
	s.owned[ipv4].holder = s.fixture.ServerUUID
	s.runtime = ipv4
}

// SetGuest chooses how the guest reacts to a shutdown.
func (s *Simulator) SetGuest(behaviour GuestBehaviour) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.guest = behaviour
}

// FailNext queues a fault for the next write of kind.
func (s *Simulator) FailNext(kind WriteKind, fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[kind] = append(s.faults[kind], fault)
}

// FailReads makes the next n server reads answer 503.
func (s *Simulator) FailReads(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readFail = n
}

// ForceStatus sets the state directly, as someone using the CloudSigma console
// would.
func (s *Simulator) ForceStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle(status)
	s.pending = nil
}

// DetachDrives removes every drive, as a concurrent edit would.
func (s *Simulator) DetachDrives() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.def["drives"] = []any{}
}

// AddUnconfiguredNIC adds a NIC that is neither private nor configured.
func (s *Simulator) AddUnconfiguredNIC() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.def["nics"] = append(s.def["nics"].([]any), map[string]any{
		"mac": "22:b8:8c:17:fe:77", "model": "virtio", "vlan": nil, "ip_v4_conf": nil, "ip_v6_conf": nil,
	})
}

// Writes returns the state-changing requests received, in order.
func (s *Simulator) Writes() []WriteKind {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]WriteKind(nil), s.writes...)
}

// Status returns the current instance status.
func (s *Simulator) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Definition returns a copy of the stored definition.
func (s *Simulator) Definition() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return roundTrip(s.def)
}

func (s *Simulator) publicNIC() map[string]any {
	for _, raw := range s.def["nics"].([]any) {
		if nic := raw.(map[string]any); nic["vlan"] == nil {
			return nic
		}
	}
	return map[string]any{}
}

// settle moves to a status and applies what booting or powering off does to the
// address. The caller holds the lock.
func (s *Simulator) settle(status string) {
	if status == "running" && s.status != "running" && s.status != "stopping" {
		conf, _ := s.publicNIC()["ip_v4_conf"].(map[string]any)
		if conf["conf"] == "static" {
			s.runtime = staticAddress(conf["ip"])
		} else if len(s.dynamic) > 0 {
			s.runtime, s.dynamic = s.dynamic[0], s.dynamic[1:]
		} else {
			s.runtime = s.fixture.DynamicIP
		}
		for ip, owned := range s.owned {
			if ip == s.runtime {
				owned.holder = s.fixture.ServerUUID
			} else if owned.holder == s.fixture.ServerUUID {
				owned.holder = ""
			}
		}
	}
	s.status = status
}

func (s *Simulator) serveServer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodPut {
		s.edit(w, r)
		return
	}
	if s.readFail > 0 {
		s.readFail--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if len(s.pending) > 0 {
		s.settle(s.pending[0])
		s.pending = s.pending[1:]
	}
	writeJSON(w, http.StatusOK, s.detail())
}

func (s *Simulator) detail() map[string]any {
	out := roundTrip(s.def)
	out["status"] = s.status
	out["runtime"] = nil
	for _, raw := range out["nics"].([]any) {
		nic := raw.(map[string]any)
		nic["runtime"] = nil
		if conf, ok := nic["ip_v4_conf"].(map[string]any); ok && conf["conf"] == "static" {
			conf["ip"] = ipLink(staticAddress(conf["ip"]))
		}
		if nic["vlan"] == nil && nic["ip_v4_conf"] != nil && s.status == "running" {
			runtime := map[string]any{"interface_type": "public", "ip_v4": ipLink(s.runtime), "ip_v6": nil, "mac": nic["mac"]}
			nic["runtime"] = runtime
			out["runtime"] = map[string]any{"active_since": "2026-12-01T00:00:00+00:00", "nics": []any{runtime}}
		}
	}
	return out
}

func (s *Simulator) serveIPs(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	objects := []any{}
	if s.status == "running" && s.owned[s.runtime] == nil {
		objects = append(objects, map[string]any{"uuid": s.runtime, "server": serverLink(s.fixture.ServerUUID), "subscription": nil})
	}
	for ip, owned := range s.owned {
		objects = append(objects, map[string]any{
			"uuid": ip, "server": serverLink(owned.holder),
			"subscription": map[string]any{"id": jsonNumber(owned.id), "resource_uri": "/api/2.0/subscriptions/" + owned.id + "/"},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"meta": map[string]any{"limit": 0, "offset": 0, "total_count": len(objects)}, "objects": objects,
	})
}

func (s *Simulator) serveAction(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kind := WriteKind(r.URL.Query().Get("do"))
	s.writes = append(s.writes, kind)
	apply := func() {
		switch {
		case kind == WriteShutdown && s.status == "running":
			switch s.guest {
			case GuestIgnores:
				s.pending = []string{"stopping", "stopping", "running"}
			case GuestPowersOffLate:
				s.pending = append([]string{"stopping", "stopping"}, repeat("running", 12)...)
				s.pending = append(s.pending, "stopped")
			default:
				s.pending = []string{"stopping", "stopped"}
			}
		case kind == WriteStart && s.status == "stopped":
			if s.guest == GuestFailsToBoot {
				s.pending = []string{"starting", "stopped"}
				return
			}
			s.pending = []string{"starting", "running"}
		}
	}
	s.answer(w, kind, http.StatusAccepted, map[string]any{"action": kind, "result": "success"}, apply)
}

func (s *Simulator) edit(w http.ResponseWriter, r *http.Request) {
	s.writes = append(s.writes, WriteEdit)
	body, _ := io.ReadAll(r.Body)
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.answer(w, WriteEdit, http.StatusOK, map[string]any{}, func() {
		if s.status != "stopped" {
			return
		}
		for _, key := range []string{"nics", "drives", "name", "cpu", "mem", "vnc_password", "meta"} {
			s.def[key] = sent[key]
		}
	})
}

func (s *Simulator) answer(w http.ResponseWriter, kind WriteKind, status int, body any, apply func()) {
	fault := Fault{Status: status, Applied: true}
	if queued := s.faults[kind]; len(queued) > 0 {
		fault, s.faults[kind] = queued[0], queued[1:]
	}
	if fault.Applied {
		apply()
	}
	if fault.Drop {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
		return
	}
	writeJSON(w, fault.Status, body)
}

func staticAddress(value any) string {
	if link, ok := value.(map[string]any); ok {
		value = link["uuid"]
	}
	address, _ := value.(string)
	return strings.TrimSpace(address)
}

func ipLink(ipv4 string) any {
	return map[string]any{"uuid": ipv4, "resource_uri": "/api/2.0/ips/" + ipv4 + "/"}
}

func serverLink(uuid string) any {
	if uuid == "" {
		return nil
	}
	return map[string]any{"uuid": uuid, "resource_uri": "/api/2.0/servers/" + uuid + "/"}
}

func repeat(value string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = value
	}
	return out
}

func roundTrip(value map[string]any) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}
