package bootstrap

import (
	"context"
	"log/slog"
	"time"
)

// operationHistoryIndexTimeout bounds the build on a large audit log.
const operationHistoryIndexTimeout = 30 * time.Minute

type operationHistoryIndexer interface {
	EnsureOperationHistoryIndexes(ctx context.Context) error
}

// EnsureOperationHistoryIndexes builds the operation history indexes in the
// background. audit_logs has no retention limit, so building its index can take
// longer than startup may. The indexes only make reads faster, so a failure is
// logged and retried on the next start instead of keeping the service down.
//
// The returned channel closes when the build ends.
func EnsureOperationHistoryIndexes(ctx context.Context, st operationHistoryIndexer) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(ctx, operationHistoryIndexTimeout)
		defer cancel()
		start := time.Now()
		if err := st.EnsureOperationHistoryIndexes(ctx); err != nil {
			slog.Warn("build operation history indexes; timeline reads stay slow until the next start succeeds", "error", err.Error())
			return
		}
		slog.Info("operation history indexes ready", "elapsed", time.Since(start).String())
	}()
	return done
}
