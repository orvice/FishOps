package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	// RegistrarProviderPorkbun is the only registrar type the first version
	// supports.
	RegistrarProviderPorkbun = "porkbun"
)

// ErrRegistrarAccountNameTaken is returned when a registrar account name
// collides with an existing account.
var ErrRegistrarAccountNameTaken = errors.New("registrar account name already exists")

// ErrInvalidRegistrarProvider is returned for an unsupported registrar type.
var ErrInvalidRegistrarProvider = errors.New("unsupported registrar provider")

// ErrRegistrarConfirmationInvalid is returned when a nameserver change
// confirmation is unknown, expired, cancelled, already used, or was prepared by
// a different admin. Every one of those cases means "prepare the change again",
// so they share one sentinel rather than telling a caller which it was.
var ErrRegistrarConfirmationInvalid = errors.New("registrar nameserver change confirmation is invalid")

// RegistrarAccount stores the API credentials FishOps uses to read and change
// nameserver delegation at a registrar.
//
// APIKey and SecretAPIKey are persisted in MongoDB but must never appear in API
// responses, audit rows or structured logs. ADR-0001 governs the storage
// trade-off; the read paths expose booleans instead.
type RegistrarAccount struct {
	ID                        string     `bson:"id" json:"id"`
	Name                      string     `bson:"name" json:"name"`
	Provider                  string     `bson:"provider" json:"provider"`
	AccountLabel              string     `bson:"account_label,omitempty" json:"account_label,omitempty"`
	Scopes                    []string   `bson:"scopes,omitempty" json:"scopes,omitempty"`
	APIKey                    string     `bson:"api_key,omitempty" json:"-"`
	SecretAPIKey              string     `bson:"secret_api_key,omitempty" json:"-"`
	NameserverManagementReady bool       `bson:"nameserver_management_ready" json:"nameserver_management_ready"`
	CredentialsVerifiedAt     *time.Time `bson:"credentials_verified_at,omitempty" json:"credentials_verified_at,omitempty"`
	CreatedAt                 time.Time  `bson:"created_at" json:"created_at"`
	UpdatedAt                 time.Time  `bson:"updated_at" json:"updated_at"`
}

// RegistrarNameserverConfirmation is a short-lived, single-use plan produced by
// a prepare call and consumed by an apply call.
//
// It stores both nameserver sets as they were observed while preparing, so the
// write is applied to exactly the difference a human reviewed: a caller cannot
// substitute a different set at submit time, and a registry change between
// prepare and apply is detected instead of silently overwritten.
type RegistrarNameserverConfirmation struct {
	ID                  string    `bson:"id" json:"id"`
	RegistrarAccountID  string    `bson:"registrar_account_id" json:"registrar_account_id"`
	Domain              string    `bson:"domain" json:"domain"`
	PreviousNameservers []string  `bson:"previous_nameservers" json:"previous_nameservers"`
	DesiredNameservers  []string  `bson:"desired_nameservers" json:"desired_nameservers"`
	NoChange            bool      `bson:"no_change" json:"no_change"`
	ConfirmedBy         string    `bson:"confirmed_by" json:"confirmed_by"`
	CreatedAt           time.Time `bson:"created_at" json:"created_at"`
	ExpiresAt           time.Time `bson:"expires_at" json:"expires_at"`
	// ConsumedAt is set when an apply used this plan; a second apply with the same
	// id is refused.
	ConsumedAt *time.Time `bson:"consumed_at,omitempty" json:"consumed_at,omitempty"`
	// CancelledAt is set when the operator dismissed the plan. Cancelling never
	// contacts the registrar.
	CancelledAt *time.Time `bson:"cancelled_at,omitempty" json:"cancelled_at,omitempty"`
}

func (s *MongoStore) registrarAccounts() *mongo.Collection {
	return s.database.Collection("registrar_accounts")
}

func (s *MongoStore) registrarConfirmations() *mongo.Collection {
	return s.database.Collection("registrar_nameserver_confirmations")
}

// EnsureRegistrarIndexes creates indexes for the registrar collections. The
// confirmation TTL index is what stops a forgotten plan from being replayable
// later, so it is not merely an optimisation.
func (s *MongoStore) EnsureRegistrarIndexes(ctx context.Context) error {
	if _, err := s.registrarAccounts().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "id", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_id"),
	}); err != nil {
		return err
	}
	if _, err := s.registrarAccounts().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "name", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_name"),
	}); err != nil {
		return err
	}
	if _, err := s.registrarAccounts().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "created_at", Value: -1}},
		Options: options.Index().SetName("created_at_desc"),
	}); err != nil {
		return err
	}
	if _, err := s.registrarConfirmations().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "id", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_id"),
	}); err != nil {
		return err
	}
	if _, err := s.registrarConfirmations().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "expires_at", Value: 1}},
		Options: options.Index().SetName("expires_at_ttl").SetExpireAfterSeconds(0),
	}); err != nil {
		return err
	}
	return nil
}

func (s *MongoStore) ListRegistrarAccounts(ctx context.Context, limit int64, pageToken string) ([]RegistrarAccount, string, error) {
	return findPage[RegistrarAccount](ctx, s.registrarAccounts(), bson.M{}, limit, pageToken, bson.D{{Key: "created_at", Value: -1}})
}

func (s *MongoStore) CreateRegistrarAccount(ctx context.Context, account RegistrarAccount) (RegistrarAccount, error) {
	now := time.Now().UTC()
	if account.ID == "" {
		account.ID = "reg_" + uuid.NewString()
	}
	account.CreatedAt = now
	account.UpdatedAt = now
	if _, err := s.registrarAccounts().InsertOne(ctx, account); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return RegistrarAccount{}, ErrRegistrarAccountNameTaken
		}
		return RegistrarAccount{}, err
	}
	return account, nil
}

func (s *MongoStore) GetRegistrarAccount(ctx context.Context, id string) (RegistrarAccount, error) {
	var account RegistrarAccount
	err := s.registrarAccounts().FindOne(ctx, bson.M{"id": id}).Decode(&account)
	return account, err
}

func (s *MongoStore) UpdateRegistrarAccount(ctx context.Context, id string, account RegistrarAccount) (RegistrarAccount, error) {
	existing, err := s.GetRegistrarAccount(ctx, id)
	if err != nil {
		return RegistrarAccount{}, err
	}
	account.ID = id
	account.CreatedAt = existing.CreatedAt
	account.UpdatedAt = time.Now().UTC()
	if _, err := s.registrarAccounts().ReplaceOne(ctx, bson.M{"id": id}, account); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return RegistrarAccount{}, ErrRegistrarAccountNameTaken
		}
		return RegistrarAccount{}, err
	}
	return account, nil
}

func (s *MongoStore) DeleteRegistrarAccount(ctx context.Context, id string) error {
	res, err := s.registrarAccounts().DeleteOne(ctx, bson.M{"id": id})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return mongo.ErrNoDocuments
	}
	return nil
}

func (s *MongoStore) CreateRegistrarNameserverConfirmation(ctx context.Context, c RegistrarNameserverConfirmation) (RegistrarNameserverConfirmation, error) {
	if c.ID == "" {
		c.ID = "rns_" + uuid.NewString()
	}
	if _, err := s.registrarConfirmations().InsertOne(ctx, c); err != nil {
		return RegistrarNameserverConfirmation{}, err
	}
	return c, nil
}

func (s *MongoStore) GetRegistrarNameserverConfirmation(ctx context.Context, id string) (RegistrarNameserverConfirmation, error) {
	var c RegistrarNameserverConfirmation
	err := s.registrarConfirmations().FindOne(ctx, bson.M{"id": id}).Decode(&c)
	return c, err
}

// ConsumeRegistrarNameserverConfirmation atomically marks a live plan used. The
// filter carries every condition in one document update, so two concurrent
// applies cannot both succeed and an expired or cancelled plan cannot be replayed.
func (s *MongoStore) ConsumeRegistrarNameserverConfirmation(ctx context.Context, id, confirmedBy string, now time.Time) (RegistrarNameserverConfirmation, error) {
	if confirmedBy == "" {
		return RegistrarNameserverConfirmation{}, ErrRegistrarConfirmationInvalid
	}
	filter := bson.M{
		"id":           id,
		"confirmed_by": confirmedBy,
		"consumed_at":  nil,
		"cancelled_at": nil,
		"expires_at":   bson.M{"$gt": now},
	}
	var c RegistrarNameserverConfirmation
	err := s.registrarConfirmations().FindOneAndUpdate(ctx,
		filter,
		bson.M{"$set": bson.M{"consumed_at": now}},
		options.FindOneAndUpdate().SetReturnDocument(options.Before),
	).Decode(&c)
	if err != nil {
		if IsNotFound(err) {
			return RegistrarNameserverConfirmation{}, ErrRegistrarConfirmationInvalid
		}
		return RegistrarNameserverConfirmation{}, err
	}
	return c, nil
}

// ReleaseRegistrarNameserverConfirmation un-consumes a plan whose apply failed
// before any registrar write was attempted, so the operator can retry with the
// same reviewed diff instead of preparing it again.
func (s *MongoStore) ReleaseRegistrarNameserverConfirmation(ctx context.Context, id string) error {
	_, err := s.registrarConfirmations().UpdateOne(ctx,
		bson.M{"id": id, "consumed_at": bson.M{"$ne": nil}, "cancelled_at": nil},
		bson.M{"$set": bson.M{"consumed_at": nil}},
	)
	return err
}

// CancelRegistrarNameserverConfirmation voids a live plan. It reports false when
// there was nothing to cancel (unknown, expired, already used or already
// cancelled) rather than an error: "already gone" is the outcome the operator
// wanted. A plan that was already applied is never voided, so a cancel can never
// hide a write that happened.
func (s *MongoStore) CancelRegistrarNameserverConfirmation(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := s.registrarConfirmations().UpdateOne(ctx,
		bson.M{"id": id, "consumed_at": nil, "cancelled_at": nil, "expires_at": bson.M{"$gt": now}},
		bson.M{"$set": bson.M{"cancelled_at": now}},
	)
	if err != nil {
		return false, err
	}
	return res.ModifiedCount == 1, nil
}
