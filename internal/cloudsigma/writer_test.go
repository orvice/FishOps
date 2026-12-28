package cloudsigma

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/cloudsigma/cloudsigmatest"
)

const staticTarget = "192.0.2.44"

func newWriterEnv(t *testing.T, settings ChangeSettings) (*cloudsigmatest.Simulator, *ChangeTarget) {
	t.Helper()
	sim := cloudsigmatest.NewSimulator()
	t.Cleanup(sim.Close)
	resolver := mustResolver(t, sim.Fixture())
	client, err := NewClient(Config{Resolver: resolver, BaseURL: sim.APIBase, AllowLoopbackHTTP: true, Timeout: 2 * time.Second},
		InstanceBinding{ServerID: "srv-1", CredentialRef: "clark-test", Region: RegionClark, InstanceUUID: sim.Fixture().ServerUUID, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	target, err := newChangeTarget(client, nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	return sim, target
}

func layoutNow(t *testing.T, target *ChangeTarget) string {
	t.Helper()
	state, err := target.Instance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state.Layout
}

func mustResolver(t *testing.T, f cloudsigmatest.Fixture) CredentialResolver {
	t.Helper()
	resolver, err := NewEnvCredentialResolver("clark-test")
	if err != nil {
		t.Fatal(err)
	}
	resolver.LookupEnv = func(name string) (string, bool) {
		switch name {
		case "FISHOPS_CLOUDSIGMA_CLARK_TEST_EMAIL":
			return f.CredentialEmail, true
		case "FISHOPS_CLOUDSIGMA_CLARK_TEST_PASSWORD":
			return f.CredentialPassword, true
		}
		return "", false
	}
	return resolver
}

// The guard, not the callers, decides which writes exist.
func TestWriteGuardPermitsOnlyThreeRequests(t *testing.T) {
	sim, target := newWriterEnv(t, ChangeSettings{Enabled: true})
	base := sim.APIBase + "servers/" + sim.Fixture().ServerUUID + "/"
	allowed := map[string]bool{
		"POST " + base + "action/?do=shutdown": true,
		"POST " + base + "action/?do=start":    true,
		"PUT " + base:                          true,
	}
	other := sim.APIBase + "servers/" + sim.Fixture().OtherServerUUID + "/"
	urls := []string{
		base, base + "action/", base + "action/?do=shutdown", base + "action/?do=start",
		base + "action/?do=stop", base + "action/?do=start&do=stop", base + "action/?do=start&x=1", base + "action/?do=clone",
		base + "?do=start", other, other + "action/?do=start", other + "action/?do=shutdown",
		sim.APIBase + "servers/", sim.APIBase + "subscriptions/", sim.APIBase + "ips/" + staticTarget + "/",
		sim.APIBase + "drives/" + sim.Fixture().SystemDriveUUID + "/",
		strings.Replace(base, "127.0.0.1", "localhost", 1) + "action/?do=start",
	}
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		for _, raw := range urls {
			before := len(sim.Requests())
			req, err := http.NewRequest(method, raw, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := target.http.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			sent := len(sim.Requests()) > before
			if want := allowed[method+" "+raw]; sent != want || (err == nil) != want {
				t.Errorf("%s %s: sent=%v err=%v, want permitted=%v", method, raw, sent, err, want)
			}
		}
	}
}

func TestWritesAreClassifiedAndNeverRepeated(t *testing.T) {
	cases := []struct {
		name  string
		fault cloudsigmatest.Fault
		want  WriteOutcome
	}{
		{"documented answer", cloudsigmatest.Fault{Status: 202, Applied: true}, WriteAccepted},
		{"rejected", cloudsigmatest.Fault{Status: 403}, WriteRejected},
		{"conflict", cloudsigmatest.Fault{Status: 409}, WriteRejected},
		{"redirect", cloudsigmatest.Fault{Status: 302}, WriteRejected},
		{"server error", cloudsigmatest.Fault{Status: 500, Applied: true}, WriteUnknown},
		{"bad gateway", cloudsigmatest.Fault{Status: 502}, WriteUnknown},
		{"request timeout", cloudsigmatest.Fault{Status: 408}, WriteUnknown},
		{"connection lost", cloudsigmatest.Fault{Drop: true, Applied: true}, WriteUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sim, target := newWriterEnv(t, ChangeSettings{Enabled: true})
			sim.FailNext(cloudsigmatest.WriteShutdown, tc.fault)
			if got := target.Shutdown(context.Background()); got.Outcome != tc.want {
				t.Fatalf("outcome = %+v, want %s", got, tc.want)
			}
			if writes := sim.Writes(); len(writes) != 1 {
				t.Fatalf("writes = %v, want exactly one", writes)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		sim, target := newWriterEnv(t, ChangeSettings{Enabled: true})
		sim.Close()
		if got := target.Start(context.Background()); got.Outcome != WriteNotSent {
			t.Fatalf("outcome = %+v, want not_sent", got)
		}
	})
	t.Run("credential missing", func(t *testing.T) {
		sim, target := newWriterEnv(t, ChangeSettings{Enabled: true})
		target.client.resolver.(*EnvCredentialResolver).LookupEnv = func(string) (string, bool) { return "", false }
		if got := target.Start(context.Background()); got.Outcome != WriteNotSent || len(sim.Requests()) != 0 {
			t.Fatalf("outcome = %+v after %d requests, want not_sent", got, len(sim.Requests()))
		}
	})
}

// A binding that did not opt in cannot be stopped or edited, but an instance that
// is already down can still be started.
func TestReadOnlyBindingRefusesDisruptiveWrites(t *testing.T) {
	sim, target := newWriterEnv(t, ChangeSettings{})
	if got := target.Shutdown(context.Background()); got.Outcome != WriteNotSent {
		t.Fatalf("shutdown = %+v", got)
	}
	sim.Own(staticTarget, "7274", "active", "")
	sim.ForceStatus("stopped")
	assignment, err := target.PrepareStaticIPv4(context.Background(), staticTarget, layoutNow(t, target))
	if err != nil {
		t.Fatal(err)
	}
	if got := target.AssignStaticIPv4(context.Background(), assignment); got.Outcome != WriteNotSent {
		t.Fatalf("assign = %+v", got)
	}
	if writes := sim.Writes(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none", writes)
	}
	if got := target.Start(context.Background()); got.Outcome != WriteAccepted {
		t.Fatalf("start = %+v", got)
	}
}

func TestStaticAssignmentChangesOnlyThePublicAddress(t *testing.T) {
	sim, target := newWriterEnv(t, ChangeSettings{Enabled: true})
	if _, err := target.PrepareStaticIPv4(context.Background(), staticTarget, layoutNow(t, target)); err == nil {
		t.Fatal("a running instance must not be edited: CloudSigma would ignore the change")
	}
	sim.ForceStatus("stopped")
	before := sim.Definition()
	state, err := target.Instance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.PrepareStaticIPv4(context.Background(), staticTarget, "another layout"); err == nil {
		t.Fatal("a definition that differs from the expected one must not be edited")
	}
	assignment, err := target.PrepareStaticIPv4(context.Background(), staticTarget, state.Layout)
	if err != nil {
		t.Fatal(err)
	}
	for _, printed := range []string{fmt.Sprint(assignment), fmt.Sprintf("%+v|%#v|%s", assignment, assignment, assignment)} {
		if strings.Contains(printed, sim.Fixture().VNCPassword) || strings.Contains(printed, "nics") {
			t.Fatalf("a prepared assignment printed its definition: %s", printed)
		}
	}
	if raw, _ := json.Marshal(assignment); string(raw) != "{}" {
		t.Fatalf("a prepared assignment serialized its definition: %s", raw)
	}
	if got := target.AssignStaticIPv4(context.Background(), assignment); got.Outcome != WriteAccepted {
		t.Fatalf("assign = %+v", got)
	}

	after := sim.Definition()
	conf := after["nics"].([]any)[0].(map[string]any)["ip_v4_conf"]
	if want := map[string]any{"conf": "static", "ip": staticTarget}; !reflect.DeepEqual(conf, want) {
		t.Fatalf("ip_v4_conf = %v, want %v", conf, want)
	}
	for _, def := range []map[string]any{before, after} {
		nic := def["nics"].([]any)[0].(map[string]any)
		delete(nic, "ip_v4_conf")
		delete(nic, "runtime")
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the edit changed more than the address:\nbefore %v\nafter  %v", before, after)
	}
	updated, err := target.Instance(context.Background())
	if err != nil || updated.ConfiguredIPv4 != staticTarget || updated.Mode != ModeStatic || updated.Layout != state.Layout {
		t.Fatalf("state after the edit = %+v, %v (layout before %s)", updated, err, state.Layout)
	}
}

func TestInstanceLayoutNoticesLostDrives(t *testing.T) {
	sim, target := newWriterEnv(t, ChangeSettings{})
	before, err := target.Instance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sim.DetachDrives()
	after, err := target.Instance(context.Background())
	if err != nil || after.Layout == before.Layout {
		t.Fatalf("layout did not change after the drives were detached: %+v, %v", after, err)
	}
}

func TestAddressControl(t *testing.T) {
	sim, target := newWriterEnv(t, ChangeSettings{})
	sim.Own(staticTarget, "7274", "active", "")
	sim.Own("203.0.113.77", "7273", "active", sim.Fixture().OtherServerUUID)
	sim.Own("203.0.113.78", "7275", "expired", "")
	cases := []struct {
		ip     string
		owned  bool
		holder AddressHolder
	}{
		{staticTarget, true, HolderNone},
		{"203.0.113.77", true, HolderOther},
		{"203.0.113.78", false, HolderNone},
		{sim.Fixture().DynamicIP, false, HolderBound},
		{"203.0.113.99", false, HolderNone},
	}
	for _, tc := range cases {
		got, err := target.AddressControl(context.Background(), tc.ip)
		if err != nil || got.Owned() != tc.owned || got.Holder != tc.holder {
			t.Errorf("%s: %+v, %v; want owned=%v holder=%s", tc.ip, got, err, tc.owned, tc.holder)
		}
	}
	if _, err := target.AddressControl(context.Background(), "../subscriptions/1"); err == nil {
		t.Error("a value that is not an address was accepted")
	}
	if n := sim.WriteRequestCount(); n != 0 {
		t.Errorf("%d write requests while reading", n)
	}
}

func TestChangeSettingsAreValidated(t *testing.T) {
	const entry = `bindings:
  - server_id: srv-1
    region: crk
    instance_uuid: 4e31777b-92b5-4633-9f31-c28443a63cfd
    credential_ref: clark-test
    enabled: true
    change:
      enabled: true
`
	resolver := mustResolver(t, cloudsigmatest.DefaultFixture())
	for extra, ok := range map[string]bool{
		"":                                       true,
		"      ddns_hostname: tw1.example.com\n": true,
		"      ddns_hostname: \"tw1.example.com/x\"\n":              false,
		"      tls_endpoint: tw1.example.com\n":                     true,
		"      tls_endpoint: tw1.example.com:8443\n":                true,
		"      tls_endpoint: \"192.0.2.1:443\"\n":                   false,
		"      tls_endpoint: \"tw1.example.com:99999\"\n":           false,
		"      verify_https_url: https://tw1.example.com/healthz\n": true,
		"      verify_https_url: http://tw1.example.com/\n":         false,
		"      verify_https_url: https://u:p@tw1.example.com/\n":    false,
		"      force_stop: true\n":                                  false,
	} {
		registry, err := ParseRegistry([]byte(entry+extra), RegistryOptions{Resolver: resolver})
		if (err == nil) != ok {
			t.Errorf("%q: err = %v, want accepted=%v", extra, err, ok)
			continue
		}
		if err != nil {
			continue
		}
		target, err := registry.ChangeTarget("srv-1")
		if err != nil || !target.Settings().Enabled {
			t.Errorf("%q: change target = %v, %v", extra, target, err)
		}
	}
	registry, err := ParseRegistry([]byte(strings.Split(entry, "    change:")[0]), RegistryOptions{Resolver: resolver})
	if err != nil {
		t.Fatal(err)
	}
	if target, err := registry.ChangeTarget("srv-1"); err != nil || target.Settings().Enabled {
		t.Errorf("an entry without a change block must stay read-only: %v", err)
	}
	if _, err := registry.ChangeTarget("srv-2"); err == nil {
		t.Error("an unbound server returned a change target")
	}
	for raw, want := range map[string]string{"a.example.com": "a.example.com 443", "a.example.com:8443": "a.example.com 8443"} {
		host, port := ChangeSettings{TLSEndpoint: raw}.TLSTarget()
		if got := fmt.Sprint(host, " ", port); got != want {
			t.Errorf("TLSTarget(%s) = %s, want %s", raw, got, want)
		}
	}
}
