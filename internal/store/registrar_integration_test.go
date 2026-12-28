package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// newRegistrarTestStore connects to the MongoDB named by FISHOPS_TEST_MONGO_URI
// and uses a throwaway database. It skips when the variable is unset, so
// `go test ./...` needs no database.
func newRegistrarTestStore(t *testing.T) *MongoStore {
	t.Helper()
	uri := testMongoURI()
	if uri == "" {
		t.Skip("FISHOPS_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("neoline_registrar_test_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	s := &MongoStore{client: client, database: db}
	if err := s.EnsureRegistrarIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	// Startup runs index creation on every boot, so it must be idempotent.
	if err := s.EnsureRegistrarIndexes(ctx); err != nil {
		t.Fatalf("second EnsureRegistrarIndexes: %v", err)
	}
	return s
}

func TestRegistrarAccountNameIsUniqueAndSecretsRoundTrip(t *testing.T) {
	s := newRegistrarTestStore(t)
	ctx := context.Background()

	created, err := s.CreateRegistrarAccount(ctx, RegistrarAccount{
		Name:                      "prod",
		Provider:                  RegistrarProviderPorkbun,
		APIKey:                    "pk1_a",
		SecretAPIKey:              "sk1_a",
		NameserverManagementReady: true,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID == "" || !strings.HasPrefix(created.ID, "reg_") {
		t.Fatalf("id = %q, want a reg_ prefix", created.ID)
	}

	// The secret is persisted (ADR-0001) and read back for the call path.
	stored, err := s.GetRegistrarAccount(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if stored.SecretAPIKey != "sk1_a" || stored.APIKey != "pk1_a" {
		t.Fatalf("credentials did not round-trip: %+v", stored)
	}

	if _, err := s.CreateRegistrarAccount(ctx, RegistrarAccount{Name: "prod"}); !errors.Is(err, ErrRegistrarAccountNameTaken) {
		t.Fatalf("duplicate name error = %v", err)
	}

	// A rename onto an existing name is refused too, and the original is untouched.
	second, err := s.CreateRegistrarAccount(ctx, RegistrarAccount{Name: "staging", Provider: RegistrarProviderPorkbun})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	second.Name = "prod"
	if _, err := s.UpdateRegistrarAccount(ctx, second.ID, second); !errors.Is(err, ErrRegistrarAccountNameTaken) {
		t.Fatalf("rename collision error = %v", err)
	}
}

func TestRegistrarConfirmationIsSingleUseAndBoundToItsPreparer(t *testing.T) {
	s := newRegistrarTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	confirmation, err := s.CreateRegistrarNameserverConfirmation(ctx, RegistrarNameserverConfirmation{
		RegistrarAccountID:  "reg_x",
		Domain:              "example.com",
		PreviousNameservers: []string{"ns1.old.com", "ns2.old.com"},
		DesiredNameservers:  []string{"ns1.new.com", "ns2.new.com"},
		ConfirmedBy:         "admin@example.test",
		CreatedAt:           now,
		ExpiresAt:           now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create confirmation: %v", err)
	}
	if confirmation.ID == "" || !strings.HasPrefix(confirmation.ID, "rns_") {
		t.Fatalf("id = %q, want an rns_ prefix", confirmation.ID)
	}

	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, confirmation.ID, "other@example.test", now); !errors.Is(err, ErrRegistrarConfirmationInvalid) {
		t.Fatalf("foreign consume error = %v", err)
	}

	consumed, err := s.ConsumeRegistrarNameserverConfirmation(ctx, confirmation.ID, "admin@example.test", now)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	if len(consumed.DesiredNameservers) != 2 || consumed.DesiredNameservers[0] != "ns1.new.com" {
		t.Fatalf("consumed plan = %+v", consumed)
	}
	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, confirmation.ID, "admin@example.test", now); !errors.Is(err, ErrRegistrarConfirmationInvalid) {
		t.Fatalf("replay error = %v", err)
	}
	// A consumed plan cannot be cancelled: the write happened and must stay
	// visible rather than being voided afterwards.
	if cancelled, err := s.CancelRegistrarNameserverConfirmation(ctx, confirmation.ID, now); err != nil || cancelled {
		t.Fatalf("cancel consumed plan = (%v, %v), want (false, nil)", cancelled, err)
	}
}

func TestRegistrarConfirmationExpiryAndRelease(t *testing.T) {
	s := newRegistrarTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	fresh, err := s.CreateRegistrarNameserverConfirmation(ctx, RegistrarNameserverConfirmation{
		Domain:              "example.com",
		PreviousNameservers: []string{"ns1.old.com", "ns2.old.com"},
		DesiredNameservers:  []string{"ns1.new.com", "ns2.new.com"},
		ConfirmedBy:         "admin@example.test",
		CreatedAt:           now,
		ExpiresAt:           now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Consuming then releasing makes the same reviewed plan usable again, which is
	// what a rejected write relies on.
	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, fresh.ID, "admin@example.test", now); err != nil {
		t.Fatalf("consume: %v", err)
	}
	if err := s.ReleaseRegistrarNameserverConfirmation(ctx, fresh.ID); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, fresh.ID, "admin@example.test", now); err != nil {
		t.Fatalf("consume after release: %v", err)
	}

	// An expired plan is refused even when it was never consumed.
	expired, err := s.CreateRegistrarNameserverConfirmation(ctx, RegistrarNameserverConfirmation{
		Domain:              "old.example.com",
		PreviousNameservers: []string{"ns1.old.com", "ns2.old.com"},
		DesiredNameservers:  []string{"ns1.new.com", "ns2.new.com"},
		ConfirmedBy:         "admin@example.test",
		CreatedAt:           now.Add(-time.Hour),
		ExpiresAt:           now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("create expired: %v", err)
	}
	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, expired.ID, "admin@example.test", now); !errors.Is(err, ErrRegistrarConfirmationInvalid) {
		t.Fatalf("expired consume error = %v", err)
	}
	if cancelled, err := s.CancelRegistrarNameserverConfirmation(ctx, expired.ID, now); err != nil || cancelled {
		t.Fatalf("cancel expired = (%v, %v), want (false, nil)", cancelled, err)
	}
}

func TestRegistrarCancelVoidsAPlanWithoutConsumingIt(t *testing.T) {
	s := newRegistrarTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	c, err := s.CreateRegistrarNameserverConfirmation(ctx, RegistrarNameserverConfirmation{
		Domain:              "example.com",
		PreviousNameservers: []string{"ns1.old.com", "ns2.old.com"},
		DesiredNameservers:  []string{"ns1.new.com", "ns2.new.com"},
		ConfirmedBy:         "admin@example.test",
		CreatedAt:           now,
		ExpiresAt:           now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	cancelled, err := s.CancelRegistrarNameserverConfirmation(ctx, c.ID, now)
	if err != nil || !cancelled {
		t.Fatalf("cancel = (%v, %v), want (true, nil)", cancelled, err)
	}
	if _, err := s.ConsumeRegistrarNameserverConfirmation(ctx, c.ID, "admin@example.test", now); !errors.Is(err, ErrRegistrarConfirmationInvalid) {
		t.Fatalf("consume cancelled plan error = %v", err)
	}
	// Cancelling twice reports false rather than an error: the intent already holds.
	if again, err := s.CancelRegistrarNameserverConfirmation(ctx, c.ID, now); err != nil || again {
		t.Fatalf("second cancel = (%v, %v), want (false, nil)", again, err)
	}
}

func TestRegistrarConfirmationCollectionCarriesATTLIndex(t *testing.T) {
	s := newRegistrarTestStore(t)
	cursor, err := s.registrarConfirmations().Indexes().List(context.Background())
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	var found bool
	for cursor.Next(context.Background()) {
		var spec struct {
			Name               string `bson:"name"`
			ExpireAfterSeconds *int32 `bson:"expireAfterSeconds"`
		}
		if err := cursor.Decode(&spec); err != nil {
			t.Fatalf("decode index: %v", err)
		}
		if spec.Name == "expires_at_ttl" {
			found = true
			if spec.ExpireAfterSeconds == nil || *spec.ExpireAfterSeconds != 0 {
				t.Fatalf("ttl index = %+v, want expireAfterSeconds 0", spec)
			}
		}
	}
	if !found {
		t.Fatal("the confirmation TTL index is missing, so a forgotten plan would stay replayable")
	}
}
