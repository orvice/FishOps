package connectapi

import (
	"strconv"

	"github.com/orvice/FishOps/internal/registrar"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

func registrarAccountToProto(a registrar.PublicAccount) *pb.RegistrarAccount {
	return &pb.RegistrarAccount{
		Id:                        a.ID,
		Name:                      a.Name,
		Provider:                  a.Provider,
		AccountLabel:              a.AccountLabel,
		Scopes:                    a.Scopes,
		ApiKeyConfigured:          a.APIKeyConfigured,
		SecretApiKeyConfigured:    a.SecretAPIKeyConfigured,
		NameserverManagementReady: a.NameserverManagementReady,
		CredentialsVerifiedAt:     timeToTSPtr(a.CredentialsVerifiedAt),
		CreatedAt:                 timeToTS(a.CreatedAt),
		UpdatedAt:                 timeToTS(a.UpdatedAt),
	}
}

func registrarDomainToProto(d registrar.Domain) *pb.RegistrarDomain {
	return &pb.RegistrarDomain{
		Domain:     d.Domain,
		Status:     d.Status,
		Tld:        d.TLD,
		ExpireDate: timeToTSPtr(d.ExpireAt),
		AutoRenew:  d.AutoRenew,
		ApiAccess:  d.APIAccess,
		NotLocal:   d.NotLocal,
	}
}

func changePlanToProto(p registrar.ChangePlan) *pb.RegistrarNameserverChangePlan {
	return &pb.RegistrarNameserverChangePlan{
		ConfirmationId:     p.ConfirmationID,
		RegistrarAccountId: p.RegistrarAccountID,
		Domain:             p.Domain,
		CurrentNameservers: p.CurrentNameservers,
		DesiredNameservers: p.DesiredNameservers,
		Added:              p.Added,
		Removed:            p.Removed,
		Warnings:           p.Warnings,
		NoChange:           p.NoChange,
		CreatedAt:          timeToTS(p.CreatedAt),
		ExpiresAt:          timeToTS(p.ExpiresAt),
	}
}

func changeResultToProto(r registrar.ChangeResult) *pb.ApplyRegistrarNameserverChangeResponse {
	return &pb.ApplyRegistrarNameserverChangeResponse{
		Outcome:              outcomeToProto(r.Outcome),
		Domain:               r.Domain,
		SubmittedNameservers: r.Submitted,
		PreviousNameservers:  r.Previous,
		ReadbackNameservers:  r.Readback,
		Warnings:             r.Warnings,
		FailureKind:          failureKindToProto(r.FailureKind),
		FailureMessage:       r.FailureMessage,
		AppliedAt:            timeToTS(r.AppliedAt),
		Verified:             r.Verified,
	}
}

func outcomeToProto(o registrar.ChangeOutcome) pb.RegistrarNameserverChangeOutcome {
	switch o {
	case registrar.OutcomeApplied:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED
	case registrar.OutcomeAppliedReadbackMismatch:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED_READBACK_MISMATCH
	case registrar.OutcomeApplyFailed:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLY_FAILED
	case registrar.OutcomeReadbackFailed:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_READBACK_FAILED
	case registrar.OutcomeUnconfirmed:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_UNCONFIRMED
	case registrar.OutcomeNoChange:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_NO_CHANGE
	default:
		return pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_UNSPECIFIED
	}
}

func failureKindToProto(k registrar.FailureKind) pb.RegistrarFailureKind {
	switch k {
	case registrar.FailureAuthentication:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_AUTHENTICATION
	case registrar.FailurePermission:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_PERMISSION
	case registrar.FailureNotFound:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_NOT_FOUND
	case registrar.FailureRateLimited:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_RATE_LIMITED
	case registrar.FailureNetwork:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_NETWORK
	case registrar.FailureUpstream:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_UPSTREAM
	case registrar.FailureInvalidResponse:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_INVALID_RESPONSE
	default:
		return pb.RegistrarFailureKind_REGISTRAR_FAILURE_KIND_UNSPECIFIED
	}
}

func boolToken(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func intToken(v int) string { return strconv.Itoa(v) }

func uintToken(v int) string { return strconv.Itoa(v) }

func parseUintToken(token string) (uint64, bool) {
	v, err := strconv.ParseUint(token, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
