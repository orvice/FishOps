package certmanager

import (
	"context"

	"github.com/orvice/FishOps/internal/store"
)

const (
	OperationSourceAPI    = "api"
	OperationSourceSystem = "system"

	OperationTriggerManual    = "manual"
	OperationTriggerAutomatic = "automatic"
)

// OperationOrigin says who or what asked for a certificate operation.
type OperationOrigin struct {
	Actor   string
	Source  string
	Trigger string
}

type operationOriginKey struct{}

// WithOperationOrigin attaches the origin recorded on operations created under
// ctx. Without it an operation is stored with no origin, which readers report as
// "not recorded" rather than guessing.
func WithOperationOrigin(ctx context.Context, origin OperationOrigin) context.Context {
	return context.WithValue(ctx, operationOriginKey{}, origin)
}

// createOperation stores op with its origin and the Servers cert is assigned to
// at this moment, so later reassignment does not rewrite history.
func (m *Manager) createOperation(ctx context.Context, cert store.ManagedCertificate, op store.CertificateOperation) (store.CertificateOperation, error) {
	origin, _ := ctx.Value(operationOriginKey{}).(OperationOrigin)
	op.ManagedCertificateID = cert.ID
	op.Actor = origin.Actor
	op.Source = origin.Source
	op.Trigger = origin.Trigger
	op.ServerIDs = append([]string{}, cert.ServerIDs...)
	return m.store.CreateCertificateOperation(ctx, op)
}
