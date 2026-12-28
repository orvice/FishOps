// Client for the admin-only RegistrarService: registrar-side nameserver
// delegation. It lives beside the main API module and reuses its transport,
// interceptor and error normalization, so the generated service stays out of
// lib/api.ts and the two do not conflict.
//
// Scope note: this module never touches A, AAAA, CNAME or any other record type.
// The only write it can perform is replacing a domain's nameserver set.
import { createClient } from "@connectrpc/connect"
import type { MessageInitShape } from "@bufbuild/protobuf"
import { timestampDate } from "@bufbuild/protobuf/wkt"
import type { Timestamp } from "@bufbuild/protobuf/wkt"

import { ApiError, call, transport } from "@/lib/api"
import {
  RegistrarService,
  RegistrarNameserverChangeOutcome,
  RegistrarFailureKind,
  type RegistrarAccount as PbRegistrarAccount,
  type RegistrarDomain as PbRegistrarDomain,
  type RegistrarNameserverChangePlan as PbChangePlan,
  type ApplyRegistrarNameserverChangeResponse as PbApplyResponse,
} from "@/gen/neoline/v1/registrar_pb"
import { RegistrarAccountSchema } from "@/gen/neoline/v1/registrar_pb"

const registrarClient = createClient(RegistrarService, transport)

function iso(ts?: Timestamp): string | undefined {
  return ts ? timestampDate(ts).toISOString() : undefined
}

export interface RegistrarAccount {
  id: string
  name: string
  provider: string
  account_label?: string
  scopes: string[]
  api_key_configured: boolean
  secret_api_key_configured: boolean
  nameserver_management_ready: boolean
  credentials_verified_at?: string
  created_at: string
  updated_at: string
}

export interface RegistrarDomain {
  domain: string
  status: string
  tld: string
  expire_date?: string
  auto_renew: boolean
  api_access: boolean
  not_local: boolean
}

export interface RegistrarNameservers {
  domain: string
  nameservers: string[]
  warnings: string[]
  read_at?: string
}

/** A reviewed change. Submitting is a separate call that consumes this plan. */
export interface RegistrarNameserverChangePlan {
  confirmation_id: string
  registrar_account_id: string
  domain: string
  current_nameservers: string[]
  desired_nameservers: string[]
  added: string[]
  removed: string[]
  warnings: string[]
  no_change: boolean
  created_at?: string
  expires_at?: string
}

// The six outcomes are deliberately distinct: "the registrar accepted the call"
// is not the same claim as "the registry now reports the new set", and the UI
// must not collapse a mismatch into a success.
export type RegistrarChangeOutcome =
  | "applied"
  | "applied_readback_mismatch"
  | "apply_failed"
  | "readback_failed"
  | "unconfirmed"
  | "no_change"
  | "unspecified"

export type RegistrarFailureKindValue =
  | "authentication"
  | "permission"
  | "not_found"
  | "rate_limited"
  | "network"
  | "upstream"
  | "invalid_response"
  | "unspecified"

export interface RegistrarChangeResult {
  outcome: RegistrarChangeOutcome
  domain: string
  submitted_nameservers: string[]
  previous_nameservers: string[]
  readback_nameservers: string[]
  warnings: string[]
  failure_kind: RegistrarFailureKindValue
  failure_message?: string
  applied_at?: string
  verified: boolean
}

export interface CreateRegistrarAccountResult {
  account: RegistrarAccount
  warnings: string[]
}

export interface RegistrarDomainPage {
  domains: RegistrarDomain[]
  next_page_token: string
  total: number
}

export const registrarQueryKeys = {
  accounts: ["registrar-accounts"] as const,
  domains: (accountId: string) => ["registrar-domains", accountId] as const,
  nameservers: (accountId: string, domain: string) =>
    ["registrar-nameservers", accountId, domain] as const,
}

// registrarAccountInit builds the writable subset of RegistrarAccount. The read
// fields are server-owned, so the init carries only what a caller may set.
function registrarAccountInit(body: {
  name: string
  provider: string
}): MessageInitShape<typeof RegistrarAccountSchema> {
  return { name: body.name, provider: body.provider }
}

function accountFromProto(a: PbRegistrarAccount): RegistrarAccount {
  return {
    id: a.id,
    name: a.name,
    provider: a.provider,
    account_label: a.accountLabel || undefined,
    scopes: [...a.scopes],
    api_key_configured: a.apiKeyConfigured,
    secret_api_key_configured: a.secretApiKeyConfigured,
    nameserver_management_ready: a.nameserverManagementReady,
    credentials_verified_at: iso(a.credentialsVerifiedAt),
    created_at: iso(a.createdAt) ?? "",
    updated_at: iso(a.updatedAt) ?? "",
  }
}

function domainFromProto(d: PbRegistrarDomain): RegistrarDomain {
  return {
    domain: d.domain,
    status: d.status,
    tld: d.tld,
    expire_date: iso(d.expireDate),
    auto_renew: d.autoRenew,
    api_access: d.apiAccess,
    not_local: d.notLocal,
  }
}

function planFromProto(p: PbChangePlan): RegistrarNameserverChangePlan {
  return {
    confirmation_id: p.confirmationId,
    registrar_account_id: p.registrarAccountId,
    domain: p.domain,
    current_nameservers: [...p.currentNameservers],
    desired_nameservers: [...p.desiredNameservers],
    added: [...p.added],
    removed: [...p.removed],
    warnings: [...p.warnings],
    no_change: p.noChange,
    created_at: iso(p.createdAt),
    expires_at: iso(p.expiresAt),
  }
}

function outcomeFromProto(o: RegistrarNameserverChangeOutcome): RegistrarChangeOutcome {
  switch (o) {
    case RegistrarNameserverChangeOutcome.APPLIED:
      return "applied"
    case RegistrarNameserverChangeOutcome.APPLIED_READBACK_MISMATCH:
      return "applied_readback_mismatch"
    case RegistrarNameserverChangeOutcome.APPLY_FAILED:
      return "apply_failed"
    case RegistrarNameserverChangeOutcome.READBACK_FAILED:
      return "readback_failed"
    case RegistrarNameserverChangeOutcome.UNCONFIRMED:
      return "unconfirmed"
    case RegistrarNameserverChangeOutcome.NO_CHANGE:
      return "no_change"
    default:
      return "unspecified"
  }
}

function failureKindFromProto(k: RegistrarFailureKind): RegistrarFailureKindValue {
  switch (k) {
    case RegistrarFailureKind.AUTHENTICATION:
      return "authentication"
    case RegistrarFailureKind.PERMISSION:
      return "permission"
    case RegistrarFailureKind.NOT_FOUND:
      return "not_found"
    case RegistrarFailureKind.RATE_LIMITED:
      return "rate_limited"
    case RegistrarFailureKind.NETWORK:
      return "network"
    case RegistrarFailureKind.UPSTREAM:
      return "upstream"
    case RegistrarFailureKind.INVALID_RESPONSE:
      return "invalid_response"
    default:
      return "unspecified"
  }
}

function changeResultFromProto(r: PbApplyResponse): RegistrarChangeResult {
  return {
    outcome: outcomeFromProto(r.outcome),
    domain: r.domain,
    submitted_nameservers: [...r.submittedNameservers],
    previous_nameservers: [...r.previousNameservers],
    readback_nameservers: [...r.readbackNameservers],
    warnings: [...r.warnings],
    failure_kind: failureKindFromProto(r.failureKind),
    failure_message: r.failureMessage || undefined,
    applied_at: iso(r.appliedAt),
    verified: r.verified,
  }
}

export const registrarApi = {
  listAccounts: () =>
    call<{ accounts: RegistrarAccount[]; next_page_token: string }>(async () => {
      const res = await registrarClient.listRegistrarAccounts({ pageSize: 200 })
      return {
        accounts: res.accounts.map(accountFromProto),
        next_page_token: res.nextPageToken,
      }
    }),

  createAccount: (body: {
    name: string
    provider?: string
    api_key: string
    secret_api_key: string
  }) =>
    call<CreateRegistrarAccountResult>(async () => {
      const res = await registrarClient.createRegistrarAccount({
        account: registrarAccountInit({
          name: body.name,
          provider: body.provider ?? "porkbun",
        }),
        apiKey: body.api_key,
        secretApiKey: body.secret_api_key,
      })
      return {
        account: accountFromProto(res.account!),
        warnings: [...res.warnings],
      }
    }),

  updateAccount: (
    id: string,
    body: {
      name: string
      provider?: string
      // Empty keeps the stored credential; both are verified together when either
      // is supplied.
      api_key?: string
      secret_api_key?: string
    }
  ) =>
    call<CreateRegistrarAccountResult>(async () => {
      const res = await registrarClient.updateRegistrarAccount({
        registrarAccountId: id,
        account: registrarAccountInit({
          name: body.name,
          provider: body.provider ?? "",
        }),
        apiKey: body.api_key ?? "",
        secretApiKey: body.secret_api_key ?? "",
      })
      return {
        account: accountFromProto(res.account!),
        warnings: [...res.warnings],
      }
    }),

  deleteAccount: (id: string) =>
    call<void>(async () => {
      await registrarClient.deleteRegistrarAccount({ registrarAccountId: id })
    }),

  listDomains: (accountId: string, search?: string) =>
    call<RegistrarDomainPage>(async () => {
      const res = await registrarClient.listRegistrarDomains({
        registrarAccountId: accountId,
        search: search ?? "",
        pageSize: 500,
      })
      return {
        domains: res.domains.map(domainFromProto),
        next_page_token: res.nextPageToken,
        total: res.total,
      }
    }),

  getNameservers: (accountId: string, domain: string) =>
    call<RegistrarNameservers>(async () => {
      const res = await registrarClient.getRegistrarDomainNameservers({
        registrarAccountId: accountId,
        domain,
      })
      return {
        domain: res.domain,
        nameservers: [...res.nameservers],
        warnings: [...res.warnings],
        read_at: iso(res.readAt),
      }
    }),

  prepareNameserverChange: (accountId: string, domain: string, nameservers: string[]) =>
    call<RegistrarNameserverChangePlan>(async () => {
      const res = await registrarClient.prepareRegistrarNameserverChange({
        registrarAccountId: accountId,
        domain,
        nameservers,
      })
      return planFromProto(res.plan!)
    }),

  cancelNameserverChange: (confirmationId: string) =>
    call<{ cancelled: boolean }>(async () => {
      const res = await registrarClient.cancelRegistrarNameserverChange({
        confirmationId,
      })
      return { cancelled: res.cancelled }
    }),

  applyNameserverChange: (confirmationId: string) =>
    call<RegistrarChangeResult>(async () => {
      const res = await registrarClient.applyRegistrarNameserverChange({
        confirmationId,
      })
      return changeResultFromProto(res)
    }),
}

export { ApiError }
