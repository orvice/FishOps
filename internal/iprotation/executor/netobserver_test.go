package executor

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/iprotation"
)

func TestCheckTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	address := netip.MustParseAddrPort(strings.TrimPrefix(server.URL, "https://"))
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	trusted := NetObserver{AllowPrivateDestinations: true, RootCAs: roots, Timeout: 2 * time.Second}
	ctx := context.Background()

	if err := trusted.CheckTLS(ctx, address, "example.com"); err != nil {
		t.Errorf("valid certificate: %v", err)
	}
	var mismatch x509.HostnameError
	if err := trusted.CheckTLS(ctx, address, "other.test"); !errors.As(err, &mismatch) {
		t.Errorf("certificate for another name: %v", err)
	}
	if err := (NetObserver{AllowPrivateDestinations: true, Timeout: 2 * time.Second}).CheckTLS(ctx, address, "example.com"); err == nil {
		t.Error("an untrusted certificate passed")
	}
	if err := (NetObserver{RootCAs: roots, Timeout: 2 * time.Second}).CheckTLS(ctx, address, "example.com"); !errors.Is(err, iprotation.ErrDestinationBlocked) {
		t.Errorf("a loopback destination was not blocked: %v", err)
	}
}
