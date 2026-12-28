package registrar

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeDomainAcceptsRegistrableNames(t *testing.T) {
	cases := map[string]string{
		"Example.COM":     "example.com",
		" example.com ":   "example.com",
		"example.com.":    "example.com",
		"sub.example.com": "sub.example.com",
		"xn--fiqs8s.cn":   "xn--fiqs8s.cn",
	}
	for in, want := range cases {
		got, err := NormalizeDomain(in)
		if err != nil {
			t.Fatalf("NormalizeDomain(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("NormalizeDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeDomainRejectsAnythingButAHostname(t *testing.T) {
	cases := []string{
		"",
		"   ",
		"com",
		"*.example.com",
		"http://example.com",
		"example.com/path",
		"example.com?query=1",
		"example.com#frag",
		"user@example.com",
		"example.com:8443",
		"192.0.2.1",
		"exa mple.com",
		"-example.com",
		"example-.com",
		strings.Repeat("a", 64) + ".com",
	}
	for _, in := range cases {
		if _, err := NormalizeDomain(in); err == nil {
			t.Fatalf("NormalizeDomain(%q) should fail", in)
		}
	}
}

func TestNormalizeNameserversSortsDeduplicatesAndBounds(t *testing.T) {
	got, err := NormalizeNameservers([]string{"NS2.Example.COM.", "ns1.example.com", "", " ns3.example.com "})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	want := []string{"ns1.example.com", "ns2.example.com", "ns3.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}

	if _, err := NormalizeNameservers([]string{"ns1.example.com", "NS1.example.com"}); !errors.Is(err, ErrDuplicateNameserver) {
		t.Fatalf("duplicate error = %v", err)
	}
	if _, err := NormalizeNameservers([]string{"ns1.example.com"}); !errors.Is(err, ErrNameserverCount) {
		t.Fatalf("count error = %v", err)
	}
	thirteen := make([]string, 0, 13)
	for i := 1; i <= 13; i++ {
		thirteen = append(thirteen, "ns"+itoa(i)+".example.com")
	}
	if _, err := NormalizeNameservers(thirteen); !errors.Is(err, ErrNameserverCount) {
		t.Fatalf("count error = %v", err)
	}
	for _, bad := range []string{"http://ns1.example.com", "ns1.example.com/x", "ns1", "10.0.0.1", "ns_1.example.com"} {
		if _, err := NormalizeNameservers([]string{bad, "ns2.example.com"}); !errors.Is(err, ErrInvalidNameserver) {
			t.Fatalf("nameserver %q error = %v", bad, err)
		}
	}
}

func TestDiffAndSetEqualityIgnoreOrderAndCase(t *testing.T) {
	added, removed := DiffNameservers(
		[]string{"ns1.old.com", "ns2.old.com"},
		[]string{"ns2.old.com", "ns1.new.com"},
	)
	if !reflect.DeepEqual(added, []string{"ns1.new.com"}) {
		t.Fatalf("added = %v", added)
	}
	if !reflect.DeepEqual(removed, []string{"ns1.old.com"}) {
		t.Fatalf("removed = %v", removed)
	}
	if !SetsEqual([]string{"NS1.example.com.", "ns2.example.com"}, []string{"ns2.example.com", "ns1.example.com"}) {
		t.Fatal("sets with the same members should be equal")
	}
	if SetsEqual([]string{"ns1.example.com"}, []string{"ns1.example.com", "ns2.example.com"}) {
		t.Fatal("different sizes are not equal")
	}
}

func TestReadNameserversToleratesAWeirdExistingSet(t *testing.T) {
	// An existing delegation is displayed as-is: a single nameserver is a real
	// (if fragile) state and must not be hidden.
	got := NormalizeReadNameservers([]string{"NS1.Example.com.", "ns1.example.com", "  "})
	if !reflect.DeepEqual(got, []string{"ns1.example.com"}) {
		t.Fatalf("read normalization = %v", got)
	}
}

func TestClassifyMapsDocumentedCodes(t *testing.T) {
	cases := []struct {
		code   string
		status int
		want   FailureKind
	}{
		{"INVALID_API_KEYS_001", 200, FailureAuthentication},
		{"INVALID_API_KEYS_002", 200, FailureAuthentication},
		{"MISSING_SECRETAPIKEY", 200, FailureAuthentication},
		{"IP_NOT_ALLOWED", 200, FailurePermission},
		{"DOMAIN_NOT_ALLOWED", 200, FailurePermission},
		{"INSUFFICIENT_SCOPE", 200, FailurePermission},
		{"API_ACCESS_DISABLED", 200, FailurePermission},
		{"DOMAIN_NOT_FOUND", 200, FailureNotFound},
		{"RATE_LIMIT_EXCEEDED", 200, FailureRateLimited},
		{"", 401, FailureAuthentication},
		{"", 403, FailurePermission},
		{"", 404, FailureNotFound},
		{"", 429, FailureRateLimited},
		{"", 500, FailureUpstream},
		{"", 503, FailureUpstream},
		{"SOMETHING_ELSE", 400, FailureUpstream},
	}
	for _, tc := range cases {
		if got := classify(tc.code, tc.status); got != tc.want {
			t.Fatalf("classify(%q, %d) = %q, want %q", tc.code, tc.status, got, tc.want)
		}
	}
}

func TestRemoteErrorMessageIsFixedPerKind(t *testing.T) {
	for _, kind := range []FailureKind{
		FailureAuthentication, FailurePermission, FailureNotFound,
		FailureRateLimited, FailureNetwork, FailureUpstream, FailureInvalidResponse,
	} {
		err := &RemoteError{Kind: kind, Op: "get_nameservers", Code: "SECRET_LOOKING_CODE"}
		msg := err.Error()
		if msg == "" || !strings.Contains(msg, "get_nameservers") {
			t.Fatalf("kind %q message = %q", kind, msg)
		}
		// The registrar code is a classification input, never part of the message a
		// client reads.
		if strings.Contains(msg, "SECRET_LOOKING_CODE") {
			t.Fatalf("kind %q message leaked the registrar code: %q", kind, msg)
		}
	}
}

func TestDomainPathSegmentStripsStructure(t *testing.T) {
	cases := map[string]string{
		"example.com":      "example.com",
		"Example.com":      "example.com",
		"example.com/../x": "example.comx",
		"a?b#c":            "abc",
	}
	for in, want := range cases {
		if got := domainPathSegment(in); got != want {
			t.Fatalf("domainPathSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePorkbunTime(t *testing.T) {
	if got := parsePorkbunTime("2027-01-15 10:00:00"); got == nil || got.Year() != 2027 {
		t.Fatalf("datetime parse = %v", got)
	}
	if got := parsePorkbunTime("2027-01-15"); got == nil || got.Month() != 1 {
		t.Fatalf("date parse = %v", got)
	}
	if got := parsePorkbunTime("not a date"); got != nil {
		t.Fatalf("unparseable value = %v, want nil", got)
	}
	if got := parsePorkbunTime(""); got != nil {
		t.Fatalf("empty value = %v, want nil", got)
	}
}
