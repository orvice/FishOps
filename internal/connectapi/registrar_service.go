package connectapi

import (
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/registrar"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// The registrar surface is a delegation manager, not a DNS manager. It reads the
// domains in a registrar account, reads one domain's nameserver set, and replaces
// that set after a human confirms the exact difference. Every handler below is
// thin: validation and the write/readback protocol live in internal/registrar.

func (s *Service) ListRegistrarAccounts(ctx context.Context, req *connect.Request[pb.ListRegistrarAccountsRequest]) (*connect.Response[pb.ListRegistrarAccountsResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	accounts, next, err := mgr.ListAccounts(ctx, pageLimit(req.Msg.GetPageSize()), req.Msg.GetPageToken())
	if err != nil {
		return nil, toConnectError(err)
	}
	out := &pb.ListRegistrarAccountsResponse{NextPageToken: next}
	for _, a := range accounts {
		out.Accounts = append(out.Accounts, registrarAccountToProto(a))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) CreateRegistrarAccount(ctx context.Context, req *connect.Request[pb.CreateRegistrarAccountRequest]) (*connect.Response[pb.CreateRegistrarAccountResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	if req.Msg.GetAccount() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("account is required"))
	}
	created, warnings, err := mgr.CreateAccount(ctx, registrar.AccountInput{
		Name:         req.Msg.GetAccount().GetName(),
		Provider:     req.Msg.GetAccount().GetProvider(),
		APIKey:       req.Msg.GetApiKey(),
		SecretAPIKey: req.Msg.GetSecretApiKey(),
	})
	if err != nil {
		return nil, toConnectError(err)
	}
	// The credential itself is never echoed; only a fixed advisory is recorded.
	recordAuditMetadata(ctx, "registrar_provider", created.Provider)
	recordAuditMetadata(ctx, "credentials_rotated", "true")
	return connect.NewResponse(&pb.CreateRegistrarAccountResponse{
		Account:  registrarAccountToProto(created),
		Warnings: warnings,
	}), nil
}

func (s *Service) GetRegistrarAccount(ctx context.Context, req *connect.Request[pb.GetRegistrarAccountRequest]) (*connect.Response[pb.GetRegistrarAccountResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	account, err := mgr.GetAccount(ctx, req.Msg.GetRegistrarAccountId())
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.GetRegistrarAccountResponse{Account: registrarAccountToProto(account)}), nil
}

func (s *Service) UpdateRegistrarAccount(ctx context.Context, req *connect.Request[pb.UpdateRegistrarAccountRequest]) (*connect.Response[pb.UpdateRegistrarAccountResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	if req.Msg.GetAccount() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("account is required"))
	}
	updated, warnings, err := mgr.UpdateAccount(ctx, req.Msg.GetRegistrarAccountId(), registrar.AccountInput{
		Name:         req.Msg.GetAccount().GetName(),
		Provider:     req.Msg.GetAccount().GetProvider(),
		APIKey:       req.Msg.GetApiKey(),
		SecretAPIKey: req.Msg.GetSecretApiKey(),
	})
	if err != nil {
		return nil, toConnectError(err)
	}
	// Only the fact that credentials changed is recorded, never the values.
	if req.Msg.GetApiKey() != "" || req.Msg.GetSecretApiKey() != "" {
		recordAuditMetadata(ctx, "credentials_rotated", "true")
	}
	return connect.NewResponse(&pb.UpdateRegistrarAccountResponse{
		Account:  registrarAccountToProto(updated),
		Warnings: warnings,
	}), nil
}

func (s *Service) DeleteRegistrarAccount(ctx context.Context, req *connect.Request[pb.DeleteRegistrarAccountRequest]) (*connect.Response[pb.DeleteRegistrarAccountResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	if err := mgr.DeleteAccount(ctx, req.Msg.GetRegistrarAccountId()); err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.DeleteRegistrarAccountResponse{}), nil
}

func (s *Service) ListRegistrarDomains(ctx context.Context, req *connect.Request[pb.ListRegistrarDomainsRequest]) (*connect.Response[pb.ListRegistrarDomainsResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	domains, total, err := mgr.ListDomains(ctx, req.Msg.GetRegistrarAccountId(), req.Msg.GetSearch())
	if err != nil {
		return nil, toConnectError(err)
	}
	// The registrar returns the whole account in one read, so the page is sliced
	// here rather than re-fetched. `total` stays the account's unfiltered count so
	// the console can show "filtered / all".
	pageSize := int(pageLimit(req.Msg.GetPageSize()))
	start := 0
	if token := strings.TrimSpace(req.Msg.GetPageToken()); token != "" {
		parsed, ok := parseUintToken(token)
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid page_token"))
		}
		start = int(parsed)
	}
	if start > len(domains) {
		start = len(domains)
	}
	end := start + pageSize
	next := ""
	if end < len(domains) {
		next = uintToken(end)
	} else {
		end = len(domains)
	}
	out := &pb.ListRegistrarDomainsResponse{Total: uint32(total), NextPageToken: next}
	for _, d := range domains[start:end] {
		out.Domains = append(out.Domains, registrarDomainToProto(d))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) GetRegistrarDomainNameservers(ctx context.Context, req *connect.Request[pb.GetRegistrarDomainNameserversRequest]) (*connect.Response[pb.GetRegistrarDomainNameserversResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	state, err := mgr.GetNameservers(ctx, req.Msg.GetRegistrarAccountId(), req.Msg.GetDomain())
	if err != nil {
		return nil, toConnectError(err)
	}
	recordAuditMetadata(ctx, "domain", state.Domain)
	return connect.NewResponse(&pb.GetRegistrarDomainNameserversResponse{
		Domain:      state.Domain,
		Nameservers: state.Nameservers,
		Warnings:    state.Warnings,
		ReadAt:      timeToTS(state.ReadAt),
	}), nil
}

func (s *Service) PrepareRegistrarNameserverChange(ctx context.Context, req *connect.Request[pb.PrepareRegistrarNameserverChangeRequest]) (*connect.Response[pb.PrepareRegistrarNameserverChangeResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	actor := registrarActor(ctx)
	plan, err := mgr.Prepare(ctx, req.Msg.GetRegistrarAccountId(), req.Msg.GetDomain(), req.Msg.GetNameservers(), actor)
	if err != nil {
		return nil, toConnectError(err)
	}
	// The diff sizes are the audit-visible facts: enough to see what was reviewed
	// without copying a nameserver list into every audit row.
	recordAuditMetadata(ctx, "domain", plan.Domain)
	recordAuditMetadata(ctx, "nameservers_added", intToken(len(plan.Added)))
	recordAuditMetadata(ctx, "nameservers_removed", intToken(len(plan.Removed)))
	recordAuditMetadata(ctx, "no_change", boolToken(plan.NoChange))
	return connect.NewResponse(&pb.PrepareRegistrarNameserverChangeResponse{Plan: changePlanToProto(plan)}), nil
}

func (s *Service) CancelRegistrarNameserverChange(ctx context.Context, req *connect.Request[pb.CancelRegistrarNameserverChangeRequest]) (*connect.Response[pb.CancelRegistrarNameserverChangeResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	cancelled, err := mgr.Cancel(ctx, req.Msg.GetConfirmationId(), registrarActor(ctx))
	if err != nil {
		return nil, toConnectError(err)
	}
	recordAuditMetadata(ctx, "cancelled", boolToken(cancelled))
	return connect.NewResponse(&pb.CancelRegistrarNameserverChangeResponse{Cancelled: cancelled}), nil
}

func (s *Service) ApplyRegistrarNameserverChange(ctx context.Context, req *connect.Request[pb.ApplyRegistrarNameserverChangeRequest]) (*connect.Response[pb.ApplyRegistrarNameserverChangeResponse], error) {
	mgr, err := s.registrarManager()
	if err != nil {
		return nil, err
	}
	result, err := mgr.Apply(ctx, req.Msg.GetConfirmationId(), registrarActor(ctx))
	if err != nil {
		return nil, toConnectError(err)
	}
	// The outcome is the one fact an audit reader needs; the nameserver lists are
	// in the response and would make every row large.
	recordAuditMetadata(ctx, "domain", result.Domain)
	recordAuditMetadata(ctx, "outcome", string(result.Outcome))
	recordAuditMetadata(ctx, "verified", boolToken(result.Verified))
	return connect.NewResponse(changeResultToProto(result)), nil
}

// registrarManager returns the registrar manager or a precise "not configured"
// error. A deployment without registrar wiring answers failed_precondition rather
// than an empty account list that would read as "no accounts configured".
func (s *Service) registrarManager() (*registrar.Manager, error) {
	if s.registrar == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("registrar management is not configured"))
	}
	return s.registrar, nil
}

// registrarActor names the person a prepared change is bound to. An empty value
// is refused downstream rather than treated as "anyone", so a confirmation can
// never be applied by a session it was not prepared under.
func registrarActor(ctx context.Context) string {
	if session, ok := sessionFromContext(ctx); ok {
		return session.Email
	}
	return ""
}
