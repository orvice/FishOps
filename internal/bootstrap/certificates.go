// Package bootstrap wires certificate-management, registrar and object storage
// runtime components for the FishOps server entrypoint.
package bootstrap

import (
	"context"
	"fmt"
	"log/slog"

	corelog "butterfly.orx.me/core/log"
	"github.com/orvice/FishOps/internal/certmanager"
	"github.com/orvice/FishOps/internal/certnotify"
	"github.com/orvice/FishOps/internal/objectstore"
	"github.com/orvice/FishOps/internal/registrar"
	"github.com/orvice/FishOps/internal/store"
)

// EnsureCertificateIndexes creates MongoDB indexes for ACME certificate
// management collections.
func EnsureCertificateIndexes(ctx context.Context, mongoStore *store.MongoStore) error {
	if err := mongoStore.EnsureNotifyGroupIndexes(ctx); err != nil {
		return fmt.Errorf("ensure notify group indexes: %w", err)
	}
	if err := mongoStore.EnsureDNSProviderAccountIndexes(ctx); err != nil {
		return fmt.Errorf("ensure dns provider account indexes: %w", err)
	}
	if err := mongoStore.EnsureRegistrarIndexes(ctx); err != nil {
		return fmt.Errorf("ensure registrar indexes: %w", err)
	}
	if err := mongoStore.EnsureCertificateIssuerIndexes(ctx); err != nil {
		return fmt.Errorf("ensure certificate issuer indexes: %w", err)
	}
	if err := mongoStore.EnsureManagedCertificateIndexes(ctx); err != nil {
		return fmt.Errorf("ensure managed certificate indexes: %w", err)
	}
	if err := mongoStore.EnsureCertificateOperationIndexes(ctx); err != nil {
		return fmt.Errorf("ensure certificate operation indexes: %w", err)
	}
	if err := mongoStore.EnsureCertificateAccessTokenIndexes(ctx); err != nil {
		return fmt.Errorf("ensure certificate access token indexes: %w", err)
	}
	return nil
}

// CertificateRuntime holds wired certificate manager and background workers.
type CertificateRuntime struct {
	Manager *certmanager.Manager
}

// InitCertificates constructs the certificate manager and notification dispatcher.
func InitCertificates(mongoStore *store.MongoStore, logger *slog.Logger) *CertificateRuntime {
	if logger == nil {
		logger = corelog.FromContext(context.Background())
	}
	certMgr := certmanager.NewManagerWithDeps(
		certmanager.NewStore(mongoStore),
		certmanager.NewCloudflareClient(nil),
		certmanager.NewLegoACMEClient(nil),
		certmanager.NewCloudflareDNSFactory(nil),
	)
	certMgr.SetLogger(logger.With("component", "certmanager"))
	certNotifier := certnotify.New(mongoStore, logger.With("component", "certnotify"))
	certMgr.SetCertNotifier(certNotifier)
	return &CertificateRuntime{Manager: certMgr}
}

// StartBackground starts the operation runner and certificate reconciler until
// ctx is canceled. reconcilerDone is closed when the reconciler loop exits.
func (r *CertificateRuntime) StartBackground(ctx context.Context, reconcilerDone chan struct{}) {
	r.Manager.StartOperationRunner(ctx)
	reconciler := certmanager.NewReconciler(r.Manager)
	go func() {
		reconciler.Start(ctx)
		close(reconcilerDone)
	}()
}

// InitRegistrar constructs the registrar nameserver-delegation manager over the
// Porkbun API client. The client is stateless: credentials are read from the
// store per call and never cached in memory beyond the request.
func InitRegistrar(mongoStore *store.MongoStore, logger *slog.Logger) *registrar.Manager {
	if logger == nil {
		logger = corelog.FromContext(context.Background())
	}
	client := registrar.NewPorkbunClient(nil)
	client.SetLogger(logger.With("component", "registrar", "registrar", "porkbun"))
	mgr := registrar.NewManager(mongoStore, client)
	mgr.SetLogger(logger.With("component", "registrar"))
	return mgr
}

// InitObjectStorage constructs the read-only Wasabi bucket browser. It holds no
// credentials; they are read from the store for each request.
func InitObjectStorage(mongoStore *store.MongoStore, logger *slog.Logger) *objectstore.Manager {
	if logger == nil {
		logger = corelog.FromContext(context.Background())
	}
	return objectstore.NewManager(mongoStore, objectstore.NewWasabiClient(), logger.With("component", "objectstore"))
}
