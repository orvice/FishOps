package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ErrKubernetesJobTemplateNameTaken reports a template name already used in the
// same cluster and namespace.
var ErrKubernetesJobTemplateNameTaken = errors.New("kubernetes job template name already exists in this namespace")

// KubernetesJobTemplate is an administrator-approved one-shot Job. It fixes
// everything the Job runs, so a caller chooses a template and nothing else.
type KubernetesJobTemplate struct {
	ID          string `bson:"id" json:"id"`
	Name        string `bson:"name" json:"name"`
	Description string `bson:"description,omitempty" json:"description,omitempty"`
	// ClusterID and Namespace are fixed when the template is created: a token is
	// granted a template by id, so moving one would move the grant with it.
	ClusterID string   `bson:"cluster_id" json:"cluster_id"`
	Namespace string   `bson:"namespace" json:"namespace"`
	Image     string   `bson:"image" json:"image"`
	Command   []string `bson:"command" json:"command"`
	Args      []string `bson:"args,omitempty" json:"args,omitempty"`
	// ServiceAccountName is empty for a Job that gets no API credential.
	ServiceAccountName string `bson:"service_account_name,omitempty" json:"service_account_name,omitempty"`
	// TimeoutSeconds becomes the Job's activeDeadlineSeconds.
	TimeoutSeconds int64     `bson:"timeout_seconds" json:"timeout_seconds"`
	Enabled        bool      `bson:"enabled" json:"enabled"`
	CreatedAt      time.Time `bson:"created_at" json:"created_at"`
	UpdatedAt      time.Time `bson:"updated_at" json:"updated_at"`
}

// KubernetesJobRun is one accepted request to run a template. Its id is derived
// from the idempotency key, so the unique index on id is what stops a repeated
// request from becoming a second Job.
type KubernetesJobRun struct {
	ID string `bson:"id" json:"id"`
	// Template is the template as it was when the run was accepted, so the record
	// still says what ran after the template is edited or deleted.
	Template KubernetesJobTemplate `bson:"template" json:"template"`
	JobName  string                `bson:"job_name" json:"job_name"`
	// SubmittedAt is nil until the cluster is known to hold the Job.
	SubmittedAt *time.Time `bson:"submitted_at,omitempty" json:"submitted_at,omitempty"`
	RequestedBy string     `bson:"requested_by,omitempty" json:"requested_by,omitempty"`
	CreatedAt   time.Time  `bson:"created_at" json:"created_at"`
}

// KubernetesJobStore persists Job templates and runs. Like KubernetesClusterStore
// it is not part of Store, so only the Kubernetes services can reach it.
type KubernetesJobStore interface {
	ListKubernetesJobTemplates(ctx context.Context) ([]KubernetesJobTemplate, error)
	GetKubernetesJobTemplate(ctx context.Context, id string) (KubernetesJobTemplate, error)
	CreateKubernetesJobTemplate(ctx context.Context, template KubernetesJobTemplate) (KubernetesJobTemplate, error)
	UpdateKubernetesJobTemplate(ctx context.Context, template KubernetesJobTemplate) (KubernetesJobTemplate, error)
	DeleteKubernetesJobTemplate(ctx context.Context, id string) error

	// ClaimKubernetesJobRun stores run unless its id exists. It returns the stored
	// run and whether this call created it.
	ClaimKubernetesJobRun(ctx context.Context, run KubernetesJobRun) (KubernetesJobRun, bool, error)
	GetKubernetesJobRun(ctx context.Context, id string) (KubernetesJobRun, error)
	MarkKubernetesJobRunSubmitted(ctx context.Context, id string, at time.Time) error
}

var _ KubernetesJobStore = (*MongoStore)(nil)

func (s *MongoStore) kubernetesJobTemplates() *mongo.Collection {
	return s.database.Collection("kubernetes_job_templates")
}

func (s *MongoStore) kubernetesJobRuns() *mongo.Collection {
	return s.database.Collection("kubernetes_job_runs")
}

// EnsureKubernetesJobIndexes creates the indexes for templates and runs. The
// unique index on a run's id is the idempotency guarantee, so startup must fail
// without it.
func (s *MongoStore) EnsureKubernetesJobIndexes(ctx context.Context) error {
	if _, err := s.kubernetesJobTemplates().Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "id", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_id"),
		},
		{
			Keys:    bson.D{{Key: "cluster_id", Value: 1}, {Key: "namespace", Value: 1}, {Key: "name", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_target_name"),
		},
	}); err != nil {
		return err
	}
	_, err := s.kubernetesJobRuns().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "id", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_id"),
	})
	return err
}

func (s *MongoStore) ListKubernetesJobTemplates(ctx context.Context) ([]KubernetesJobTemplate, error) {
	cursor, err := s.kubernetesJobTemplates().Find(ctx, bson.M{}, options.Find().SetSort(bson.D{
		{Key: "cluster_id", Value: 1}, {Key: "namespace", Value: 1}, {Key: "name", Value: 1},
	}))
	if err != nil {
		return nil, err
	}
	templates := make([]KubernetesJobTemplate, 0)
	if err := cursor.All(ctx, &templates); err != nil {
		return nil, err
	}
	return templates, nil
}

func (s *MongoStore) GetKubernetesJobTemplate(ctx context.Context, id string) (KubernetesJobTemplate, error) {
	var template KubernetesJobTemplate
	err := s.kubernetesJobTemplates().FindOne(ctx, bson.M{"id": id}).Decode(&template)
	return template, err
}

func (s *MongoStore) CreateKubernetesJobTemplate(ctx context.Context, template KubernetesJobTemplate) (KubernetesJobTemplate, error) {
	template.ID = NewKubernetesJobTemplateID()
	template.CreatedAt = time.Now().UTC()
	template.UpdatedAt = template.CreatedAt
	if _, err := s.kubernetesJobTemplates().InsertOne(ctx, template); err != nil {
		return KubernetesJobTemplate{}, jobTemplateWriteError(err)
	}
	return template, nil
}

// UpdateKubernetesJobTemplate replaces a template's editable fields. The cluster
// and namespace are never written.
func (s *MongoStore) UpdateKubernetesJobTemplate(ctx context.Context, template KubernetesJobTemplate) (KubernetesJobTemplate, error) {
	var updated KubernetesJobTemplate
	err := s.kubernetesJobTemplates().FindOneAndUpdate(ctx,
		bson.M{"id": template.ID},
		bson.M{"$set": bson.M{
			"name":                 template.Name,
			"description":          template.Description,
			"image":                template.Image,
			"command":              template.Command,
			"args":                 template.Args,
			"service_account_name": template.ServiceAccountName,
			"timeout_seconds":      template.TimeoutSeconds,
			"enabled":              template.Enabled,
			"updated_at":           time.Now().UTC(),
		}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updated)
	if err != nil {
		return KubernetesJobTemplate{}, jobTemplateWriteError(err)
	}
	return updated, nil
}

func (s *MongoStore) DeleteKubernetesJobTemplate(ctx context.Context, id string) error {
	res, err := s.kubernetesJobTemplates().DeleteOne(ctx, bson.M{"id": id})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return mongo.ErrNoDocuments
	}
	return nil
}

func (s *MongoStore) ClaimKubernetesJobRun(ctx context.Context, run KubernetesJobRun) (KubernetesJobRun, bool, error) {
	_, err := s.kubernetesJobRuns().InsertOne(ctx, run)
	if err == nil {
		return run, true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return KubernetesJobRun{}, false, err
	}
	existing, err := s.GetKubernetesJobRun(ctx, run.ID)
	return existing, false, err
}

func (s *MongoStore) GetKubernetesJobRun(ctx context.Context, id string) (KubernetesJobRun, error) {
	var run KubernetesJobRun
	err := s.kubernetesJobRuns().FindOne(ctx, bson.M{"id": id}).Decode(&run)
	return run, err
}

func (s *MongoStore) MarkKubernetesJobRunSubmitted(ctx context.Context, id string, at time.Time) error {
	res, err := s.kubernetesJobRuns().UpdateOne(ctx, bson.M{"id": id}, bson.M{"$set": bson.M{"submitted_at": at.UTC()}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return mongo.ErrNoDocuments
	}
	return nil
}

// NewKubernetesJobTemplateID returns a template id. It is random, so a deleted
// template's id is never reused and a token granted it gains nothing later.
func NewKubernetesJobTemplateID() string {
	return "kjt_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func jobTemplateWriteError(err error) error {
	if mongo.IsDuplicateKeyError(err) {
		return ErrKubernetesJobTemplateNameTaken
	}
	return err
}
