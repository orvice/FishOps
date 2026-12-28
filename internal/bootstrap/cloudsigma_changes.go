package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/change"
	"github.com/orvice/FishOps/internal/iprotation/executor"
	"github.com/orvice/FishOps/internal/store"
)

// InitCloudSigmaChanges builds the controlled address change for the bound
// instances. It returns nil when none is bound, unless a change was left open: its
// instance may be down, so it has to stay visible.
func InitCloudSigmaChanges(ctx context.Context, st *store.MongoStore, registry *cloudsigma.Registry) (*change.Service, error) {
	if !registry.Enabled() {
		open, err := st.HasOpenCloudSigmaChange(ctx)
		if err != nil {
			return nil, fmt.Errorf("look for open cloudsigma changes: %w", err)
		}
		if !open {
			return nil, nil
		}
		slog.Warn("a cloudsigma change is open but its binding is gone; restore the binding or close the change")
	}
	if err := st.EnsureCloudSigmaChangeIndexes(ctx); err != nil {
		return nil, fmt.Errorf("ensure cloudsigma change indexes: %w", err)
	}
	return change.New(st, registry, executor.NetObserver{}, httpRotationConflict(st),
		slog.Default().With("component", "cloudsigma-change"), change.Config{}), nil
}

type rotationReader interface {
	GetIPRotationConfig(ctx context.Context, serverID string) (store.IPRotationConfig, error)
	FindInFlightIPRotationOperation(ctx context.Context, serverID string) (store.IPRotationOperation, error)
}

// httpRotationConflict reports whether the HTTP rotation could change the same
// server's address: it is enabled, or one of its operations is still open.
func httpRotationConflict(st rotationReader) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, serverID string) (bool, error) {
		cfg, err := st.GetIPRotationConfig(ctx, serverID)
		if err == nil && cfg.Enabled {
			return true, nil
		}
		if err != nil && !errors.Is(err, store.ErrIPRotationConfigNotFound) {
			return false, err
		}
		_, err = st.FindInFlightIPRotationOperation(ctx, serverID)
		if store.IsNotFound(err) {
			return false, nil
		}
		return err == nil, err
	}
}
