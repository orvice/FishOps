package registrar

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// fakeStore is an in-memory Store for the manager tests. It reproduces the two
// behaviours the manager depends on: single-use confirmations and a cancel that
// cannot void a consumed plan.
type fakeStore struct {
	mu            sync.Mutex
	accounts      map[string]store.RegistrarAccount
	order         []string
	confirmations map[string]store.RegistrarNameserverConfirmation
	seq           int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		accounts:      map[string]store.RegistrarAccount{},
		confirmations: map[string]store.RegistrarNameserverConfirmation{},
	}
}

func (f *fakeStore) ListRegistrarAccounts(_ context.Context, limit int64, _ string) ([]store.RegistrarAccount, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.RegistrarAccount, 0, len(f.order))
	for _, id := range f.order {
		out = append(out, f.accounts[id])
	}
	if limit > 0 && int64(len(out)) > limit {
		out = out[:limit]
	}
	return out, "", nil
}

func (f *fakeStore) CreateRegistrarAccount(_ context.Context, account store.RegistrarAccount) (store.RegistrarAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.accounts {
		if existing.Name == account.Name {
			return store.RegistrarAccount{}, store.ErrRegistrarAccountNameTaken
		}
	}
	f.seq++
	account.ID = "reg_" + itoa(f.seq)
	now := time.Now().UTC()
	account.CreatedAt = now
	account.UpdatedAt = now
	f.accounts[account.ID] = account
	f.order = append(f.order, account.ID)
	return account, nil
}

func (f *fakeStore) GetRegistrarAccount(_ context.Context, id string) (store.RegistrarAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	account, ok := f.accounts[id]
	if !ok {
		return store.RegistrarAccount{}, mongo.ErrNoDocuments
	}
	return account, nil
}

func (f *fakeStore) UpdateRegistrarAccount(_ context.Context, id string, account store.RegistrarAccount) (store.RegistrarAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, ok := f.accounts[id]
	if !ok {
		return store.RegistrarAccount{}, mongo.ErrNoDocuments
	}
	account.ID = id
	account.CreatedAt = existing.CreatedAt
	account.UpdatedAt = time.Now().UTC()
	f.accounts[id] = account
	return account, nil
}

func (f *fakeStore) DeleteRegistrarAccount(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.accounts[id]; !ok {
		return mongo.ErrNoDocuments
	}
	delete(f.accounts, id)
	for i, existing := range f.order {
		if existing == id {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeStore) CreateRegistrarNameserverConfirmation(_ context.Context, c store.RegistrarNameserverConfirmation) (store.RegistrarNameserverConfirmation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	c.ID = "rns_" + itoa(f.seq)
	f.confirmations[c.ID] = c
	return c, nil
}

func (f *fakeStore) GetRegistrarNameserverConfirmation(_ context.Context, id string) (store.RegistrarNameserverConfirmation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.confirmations[id]
	if !ok {
		return store.RegistrarNameserverConfirmation{}, mongo.ErrNoDocuments
	}
	return c, nil
}

func (f *fakeStore) ConsumeRegistrarNameserverConfirmation(_ context.Context, id, confirmedBy string, now time.Time) (store.RegistrarNameserverConfirmation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.confirmations[id]
	if !ok || c.ConfirmedBy != confirmedBy || c.ConsumedAt != nil || c.CancelledAt != nil || !now.Before(c.ExpiresAt) {
		return store.RegistrarNameserverConfirmation{}, store.ErrRegistrarConfirmationInvalid
	}
	at := now
	c.ConsumedAt = &at
	f.confirmations[id] = c
	return c, nil
}

func (f *fakeStore) ReleaseRegistrarNameserverConfirmation(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.confirmations[id]
	if !ok || c.CancelledAt != nil {
		return nil
	}
	c.ConsumedAt = nil
	f.confirmations[id] = c
	return nil
}

func (f *fakeStore) CancelRegistrarNameserverConfirmation(_ context.Context, id string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.confirmations[id]
	if !ok || c.ConsumedAt != nil || c.CancelledAt != nil || !now.Before(c.ExpiresAt) {
		return false, nil
	}
	at := now
	c.CancelledAt = &at
	f.confirmations[id] = c
	return true, nil
}

// confirmationIDs returns every stored confirmation id, sorted, for assertions.
func (f *fakeStore) confirmationIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.confirmations))
	for id := range f.confirmations {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}
