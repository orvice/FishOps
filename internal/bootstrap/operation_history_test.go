package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"
)

type indexerFunc func(context.Context) error

func (f indexerFunc) EnsureOperationHistoryIndexes(ctx context.Context) error { return f(ctx) }

func TestOperationHistoryIndexBuildNeitherBlocksNorFailsStartup(t *testing.T) {
	release := make(chan struct{})
	done := EnsureOperationHistoryIndexes(context.Background(), indexerFunc(func(context.Context) error {
		<-release
		return errors.New("index build failed")
	}))
	select {
	case <-done:
		t.Fatal("the build cannot have ended yet")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a failed build must still end")
	}
}

func TestOperationHistoryIndexBuildStopsOnShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := EnsureOperationHistoryIndexes(ctx, indexerFunc(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}))
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the build ignored shutdown")
	}
}
