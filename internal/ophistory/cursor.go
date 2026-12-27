package ophistory

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/orvice/FishOps/internal/store"
)

// position is the last record a page consumed. The timeline is ordered by start
// time descending, then sourceOrder, then record id descending, which is a total
// order even when sources share an id or an instant.
type position struct {
	at     time.Time
	source Source
	id     string
}

func compareOperations(a, b Operation) int {
	return cmp.Or(
		b.StartedAt.Compare(a.StartedAt),
		cmp.Compare(slices.Index(sourceOrder, a.Source), slices.Index(sourceOrder, b.Source)),
		strings.Compare(b.recordID, a.recordID),
	)
}

// within translates the position for the source at rank in sourceOrder.
func (p *position) within(rank int) *store.OperationPosition {
	if p == nil {
		return nil
	}
	out := &store.OperationPosition{At: p.at}
	switch consumed := slices.Index(sourceOrder, p.source); {
	case rank == consumed:
		out.AfterID = p.id
	case rank > consumed:
		out.Inclusive = true
	}
	return out
}

type tokenPayload struct {
	// AtMillis matches the precision MongoDB stores.
	AtMillis int64  `json:"t"`
	Source   Source `json:"s"`
	ID       string `json:"i"`
}

func (p *position) encode() string {
	raw, _ := json.Marshal(tokenPayload{AtMillis: p.at.UnixMilli(), Source: p.source, ID: p.id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeToken(token string) (*position, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, ErrInvalidPageToken
	}
	var payload tokenPayload
	if err := json.Unmarshal(raw, &payload); err != nil || payload.ID == "" || !slices.Contains(sourceOrder, payload.Source) {
		return nil, ErrInvalidPageToken
	}
	return &position{at: time.UnixMilli(payload.AtMillis).UTC(), source: payload.Source, id: payload.ID}, nil
}
