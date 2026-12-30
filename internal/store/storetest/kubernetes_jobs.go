package storetest

import (
	"context"
	"sort"
	"time"

	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var _ store.KubernetesJobStore = (*Memory)(nil)

func (m *Memory) ListKubernetesJobTemplates(context.Context) ([]store.KubernetesJobTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.KubernetesJobTemplate, 0, len(m.k8sJobTemplates))
	for _, template := range m.k8sJobTemplates {
		out = append(out, template)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) GetKubernetesJobTemplate(_ context.Context, id string) (store.KubernetesJobTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	template, ok := m.k8sJobTemplates[id]
	if !ok {
		return store.KubernetesJobTemplate{}, mongo.ErrNoDocuments
	}
	return template, nil
}

func (m *Memory) CreateKubernetesJobTemplate(_ context.Context, template store.KubernetesJobTemplate) (store.KubernetesJobTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	template.ID = store.NewKubernetesJobTemplateID()
	if m.jobTemplateNameTaken(template) {
		return store.KubernetesJobTemplate{}, store.ErrKubernetesJobTemplateNameTaken
	}
	template.CreatedAt = time.Now().UTC()
	template.UpdatedAt = template.CreatedAt
	m.k8sJobTemplates[template.ID] = template
	return template, nil
}

func (m *Memory) UpdateKubernetesJobTemplate(_ context.Context, template store.KubernetesJobTemplate) (store.KubernetesJobTemplate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.k8sJobTemplates[template.ID]
	if !ok {
		return store.KubernetesJobTemplate{}, mongo.ErrNoDocuments
	}
	template.ClusterID = existing.ClusterID
	template.Namespace = existing.Namespace
	template.CreatedAt = existing.CreatedAt
	if m.jobTemplateNameTaken(template) {
		return store.KubernetesJobTemplate{}, store.ErrKubernetesJobTemplateNameTaken
	}
	template.UpdatedAt = time.Now().UTC()
	m.k8sJobTemplates[template.ID] = template
	return template, nil
}

func (m *Memory) DeleteKubernetesJobTemplate(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.k8sJobTemplates[id]; !ok {
		return mongo.ErrNoDocuments
	}
	delete(m.k8sJobTemplates, id)
	return nil
}

func (m *Memory) ClaimKubernetesJobRun(_ context.Context, run store.KubernetesJobRun) (store.KubernetesJobRun, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.k8sJobRuns[run.ID]; ok {
		return existing, false, nil
	}
	m.k8sJobRuns[run.ID] = run
	return run, true, nil
}

func (m *Memory) GetKubernetesJobRun(_ context.Context, id string) (store.KubernetesJobRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.k8sJobRuns[id]
	if !ok {
		return store.KubernetesJobRun{}, mongo.ErrNoDocuments
	}
	return run, nil
}

func (m *Memory) MarkKubernetesJobRunSubmitted(_ context.Context, id string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.k8sJobRuns[id]
	if !ok {
		return mongo.ErrNoDocuments
	}
	run.SubmittedAt = &at
	m.k8sJobRuns[id] = run
	return nil
}

// PutKubernetesJobRun overwrites a run, so tests can recreate an interrupted one.
func (m *Memory) PutKubernetesJobRun(run store.KubernetesJobRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.k8sJobRuns[run.ID] = run
}

func (m *Memory) jobTemplateNameTaken(template store.KubernetesJobTemplate) bool {
	for _, other := range m.k8sJobTemplates {
		if other.ID != template.ID && other.Name == template.Name &&
			other.ClusterID == template.ClusterID && other.Namespace == template.Namespace {
			return true
		}
	}
	return false
}
