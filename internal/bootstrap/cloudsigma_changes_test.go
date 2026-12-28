package bootstrap

import (
	"context"
	"errors"
	"testing"

	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type rotationFacts struct {
	cfg    store.IPRotationConfig
	cfgErr error
	opErr  error
}

func (f rotationFacts) GetIPRotationConfig(context.Context, string) (store.IPRotationConfig, error) {
	return f.cfg, f.cfgErr
}

func (f rotationFacts) FindInFlightIPRotationOperation(context.Context, string) (store.IPRotationOperation, error) {
	return store.IPRotationOperation{}, f.opErr
}

func TestHTTPRotationConflict(t *testing.T) {
	down := errors.New("down")
	for name, tc := range map[string]struct {
		facts    rotationFacts
		conflict bool
		err      error
	}{
		"not configured":             {rotationFacts{cfgErr: store.ErrIPRotationConfigNotFound, opErr: mongo.ErrNoDocuments}, false, nil},
		"configured but disabled":    {rotationFacts{opErr: mongo.ErrNoDocuments}, false, nil},
		"enabled":                    {rotationFacts{cfg: store.IPRotationConfig{Enabled: true}, opErr: mongo.ErrNoDocuments}, true, nil},
		"disabled with an open one":  {rotationFacts{}, true, nil},
		"config unreadable":          {rotationFacts{cfgErr: down}, false, down},
		"open operations unreadable": {rotationFacts{opErr: down}, false, down},
	} {
		got, err := httpRotationConflict(tc.facts)(context.Background(), "srv-1")
		if got != tc.conflict || !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, %v; want %v, %v", name, got, err, tc.conflict, tc.err)
		}
	}
}

func TestInitCloudSigmaChangesWithoutBindings(t *testing.T) {
	registry, err := cloudsigma.LoadRegistry("", cloudsigma.RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The store is not touched, so an unconfigured deployment gains no collection.
	if svc, err := InitCloudSigmaChanges(context.Background(), nil, registry); svc != nil || err != nil {
		t.Fatalf("got %v, %v", svc, err)
	}
}
