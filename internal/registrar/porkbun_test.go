package registrar

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPorkbunClientUsesHeaderAuthAndNeverSendsCredentialsInBody(t *testing.T) {
	var gotHeaders http.Header
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		buf := make([]byte, 512)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"SUCCESS","ns":["ns1.example.com","ns2.example.com"]}`))
	}))
	defer server.Close()

	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	_, err := client.GetNameservers(context.Background(), Credentials{APIKey: "pk1_x", SecretAPIKey: "sk1_y"}, "example.com")
	if err != nil {
		t.Fatalf("get nameservers: %v", err)
	}
	if gotHeaders.Get("X-API-Key") != "pk1_x" || gotHeaders.Get("X-Secret-API-Key") != "sk1_y" {
		t.Fatalf("auth headers missing: %v", gotHeaders)
	}
	if strings.Contains(gotBody, "sk1_y") || strings.Contains(gotBody, "pk1_x") {
		t.Fatalf("credentials must not be in the request body: %q", gotBody)
	}
}

func TestPorkbunClientRefusesRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// If the credential follows the redirect, it lands here.
		if r.Header.Get("X-Secret-API-Key") != "" {
			t.Errorf("credential followed the redirect to another host")
		}
		_, _ = w.Write([]byte(`{"status":"SUCCESS","ns":["ns1.example.com","ns2.example.com"]}`))
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/domain/getNs/example.com", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	client := NewPorkbunClient(redirector.Client(), WithPorkbunBaseURL(redirector.URL))
	_, err := client.GetNameservers(context.Background(), Credentials{APIKey: "pk1_x", SecretAPIKey: "sk1_y"}, "example.com")
	if err == nil {
		t.Fatal("a redirect should fail rather than forward the credential")
	}
	remote, ok := AsRemote(err)
	if !ok || remote.Kind != FailureNetwork {
		t.Fatalf("error = %v, want a network failure", err)
	}
}

func TestPorkbunClientTreatsMissingNSFieldAsInvalidResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"SUCCESS"}`))
	}))
	defer server.Close()

	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	_, err := client.GetNameservers(context.Background(), Credentials{APIKey: "k", SecretAPIKey: "s"}, "example.com")
	remote, ok := AsRemote(err)
	if !ok || remote.Kind != FailureInvalidResponse {
		t.Fatalf("error = %v, want invalid_response", err)
	}
}

func TestPorkbunClientClassifiesAnEmptyBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	_, err := client.GetNameservers(context.Background(), Credentials{APIKey: "k", SecretAPIKey: "s"}, "example.com")
	remote, ok := AsRemote(err)
	if !ok || remote.Kind != FailureInvalidResponse {
		t.Fatalf("error = %v, want invalid_response", err)
	}
}

func TestPorkbunClientPassesWarningsThrough(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/domain/updateNs/") {
			_, _ = w.Write([]byte(`{"status":"SUCCESS","warnings":["domain is not delegated to Porkbun"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"SUCCESS","ns":["ns1.example.com","ns2.example.com"]}`))
	}))
	defer server.Close()

	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	warnings, err := client.UpdateNameservers(context.Background(), Credentials{APIKey: "k", SecretAPIKey: "s"}, "example.com",
		[]string{"ns1.example.com", "ns2.example.com"})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "not delegated") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestPorkbunClientFollowsTheDomainCursorUntilAShortPage(t *testing.T) {
	var starts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 128)
		n, _ := r.Body.Read(buf)
		starts = append(starts, string(buf[:n]))
		if strings.Contains(string(buf[:n]), `"start":0`) {
			// A full page keeps the client going.
			page := make([]string, 0, 1000)
			for i := 0; i < 1000; i++ {
				page = append(page, `{"domain":"d`+itoa(i)+`.com"}`)
			}
			_, _ = w.Write([]byte(`{"status":"SUCCESS","count":1000,"domains":[` + strings.Join(page, ",") + `]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"SUCCESS","count":1,"domains":[{"domain":"last.com"}]}`))
	}))
	defer server.Close()

	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	domains, err := client.ListDomains(context.Background(), Credentials{APIKey: "k", SecretAPIKey: "s"})
	if err != nil {
		t.Fatalf("list domains: %v", err)
	}
	if len(domains) != 1001 {
		t.Fatalf("domains = %d, want 1001", len(domains))
	}
	if len(starts) != 2 {
		t.Fatalf("requests = %d, want 2 (one full page, one short)", len(starts))
	}
	if !strings.Contains(starts[1], `"start":1000`) {
		t.Fatalf("second page should start at 1000: %s", starts[1])
	}
}
