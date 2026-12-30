package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/orvice/FishOps/internal/store"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Job template limits.
const (
	defaultJobTimeoutSeconds = 600
	maxJobTimeoutSeconds     = 6 * 60 * 60
	maxJobTemplateNameLength = 63
)

var (
	// ErrJobsNotConfigured reports that no Job store is wired.
	ErrJobsNotConfigured = errors.New("kubernetes jobs are not configured")
	// ErrJobTemplateInvalid reports a template that cannot be saved. It is wrapped
	// with the field at fault.
	ErrJobTemplateInvalid = errors.New("kubernetes job template is invalid")
	// ErrJobTemplateNotFound reports a template id that is not stored.
	ErrJobTemplateNotFound = errors.New("kubernetes job template not found")
	// ErrJobStoreUnavailable reports that templates or runs could not be read or
	// written.
	ErrJobStoreUnavailable = errors.New("kubernetes job records are unavailable")
)

// JobTemplateManager is the administrator's side of Job templates: it decides what
// may run. Running one is Service.RunJob.
type JobTemplateManager struct {
	store    store.KubernetesJobStore
	registry *Registry
}

// NewJobTemplateManager builds the manager. The registry is used only to check that
// a template names a cluster that exists.
func NewJobTemplateManager(jobs store.KubernetesJobStore, registry *Registry) *JobTemplateManager {
	return &JobTemplateManager{store: jobs, registry: registry}
}

func (m *JobTemplateManager) List(ctx context.Context, p Principal) ([]store.KubernetesJobTemplate, error) {
	if err := m.authorize(p); err != nil {
		return nil, err
	}
	return m.store.ListKubernetesJobTemplates(ctx)
}

func (m *JobTemplateManager) Create(ctx context.Context, p Principal, template store.KubernetesJobTemplate) (store.KubernetesJobTemplate, error) {
	if err := m.authorize(p); err != nil {
		return store.KubernetesJobTemplate{}, err
	}
	template.ClusterID = strings.TrimSpace(template.ClusterID)
	template.Namespace = strings.TrimSpace(template.Namespace)
	if !m.registry.Has(template.ClusterID) {
		return store.KubernetesJobTemplate{}, fmt.Errorf("%w: cluster_id %q does not exist", ErrJobTemplateInvalid, template.ClusterID)
	}
	if problems := validation.IsDNS1123Label(template.Namespace); len(problems) > 0 {
		return store.KubernetesJobTemplate{}, fmt.Errorf("%w: namespace: %s", ErrJobTemplateInvalid, problems[0])
	}
	template, err := normalizeJobTemplate(template)
	if err != nil {
		return store.KubernetesJobTemplate{}, err
	}
	return m.store.CreateKubernetesJobTemplate(ctx, template)
}

// Update replaces a template's editable fields and also returns the previous
// version, for the audit row. The cluster and namespace cannot change.
func (m *JobTemplateManager) Update(ctx context.Context, p Principal, template store.KubernetesJobTemplate) (before, after store.KubernetesJobTemplate, err error) {
	if err := m.authorize(p); err != nil {
		return before, after, err
	}
	template, err = normalizeJobTemplate(template)
	if err != nil {
		return before, after, err
	}
	if before, err = m.get(ctx, template.ID); err != nil {
		return before, after, err
	}
	after, err = m.store.UpdateKubernetesJobTemplate(ctx, template)
	return before, after, jobTemplateNotFound(err)
}

// Delete removes a template and returns it, for the audit row. Runs keep their own
// copy, so their history stays readable.
func (m *JobTemplateManager) Delete(ctx context.Context, p Principal, id string) (store.KubernetesJobTemplate, error) {
	if err := m.authorize(p); err != nil {
		return store.KubernetesJobTemplate{}, err
	}
	template, err := m.get(ctx, id)
	if err != nil {
		return store.KubernetesJobTemplate{}, err
	}
	return template, jobTemplateNotFound(m.store.DeleteKubernetesJobTemplate(ctx, id))
}

// ValidateGrant checks a token's template allowlist against its cluster allowlist.
// A template on a cluster the token cannot reach would never run, and the token
// list would still show it as granted.
func (m *JobTemplateManager) ValidateGrant(ctx context.Context, clusters, templates []string) error {
	if len(templates) == 0 {
		return nil
	}
	if m == nil || m.store == nil {
		return ErrJobsNotConfigured
	}
	for _, id := range templates {
		template, err := m.get(ctx, id)
		if err != nil {
			if errors.Is(err, ErrJobTemplateNotFound) {
				return fmt.Errorf("%w: %q", ErrJobTemplateNotFound, id)
			}
			return err
		}
		if !slices.Contains(clusters, EveryCluster) && !slices.Contains(clusters, template.ClusterID) {
			return fmt.Errorf("%w: %q runs on cluster %q, which the token may not access",
				ErrJobTemplateTargetMismatch, template.Name, template.ClusterID)
		}
	}
	return nil
}

func (m *JobTemplateManager) authorize(p Principal) error {
	if m == nil || m.store == nil {
		return ErrJobsNotConfigured
	}
	return p.AuthorizeManagement()
}

func (m *JobTemplateManager) get(ctx context.Context, id string) (store.KubernetesJobTemplate, error) {
	template, err := m.store.GetKubernetesJobTemplate(ctx, id)
	return template, jobTemplateNotFound(err)
}

func jobTemplateNotFound(err error) error {
	if store.IsNotFound(err) {
		return ErrJobTemplateNotFound
	}
	return err
}

func normalizeJobTemplate(template store.KubernetesJobTemplate) (store.KubernetesJobTemplate, error) {
	invalid := func(format string, args ...any) (store.KubernetesJobTemplate, error) {
		return store.KubernetesJobTemplate{}, fmt.Errorf("%w: "+format, append([]any{ErrJobTemplateInvalid}, args...)...)
	}

	template.Name = strings.TrimSpace(template.Name)
	template.Description = strings.TrimSpace(template.Description)
	template.Image = strings.TrimSpace(template.Image)
	template.ServiceAccountName = strings.TrimSpace(template.ServiceAccountName)

	if template.Name == "" || len(template.Name) > maxJobTemplateNameLength {
		return invalid("name must be 1 to %d bytes", maxJobTemplateNameLength)
	}
	if template.Image == "" || strings.ContainsAny(template.Image, " \t\r\n") {
		return invalid("image is required and must not contain spaces")
	}
	// The image's own entrypoint is not used, so that the template shows exactly what
	// was approved.
	if len(template.Command) == 0 || strings.TrimSpace(template.Command[0]) == "" {
		return invalid("command is required")
	}
	if template.ServiceAccountName != "" {
		if problems := validation.IsDNS1123Subdomain(template.ServiceAccountName); len(problems) > 0 {
			return invalid("service_account_name: %s", problems[0])
		}
	}
	if template.TimeoutSeconds == 0 {
		template.TimeoutSeconds = defaultJobTimeoutSeconds
	}
	if template.TimeoutSeconds < 1 || template.TimeoutSeconds > maxJobTimeoutSeconds {
		return invalid("timeout_seconds must be between 1 and %d", maxJobTimeoutSeconds)
	}
	return template, nil
}
