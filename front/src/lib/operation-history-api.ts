// Client for the read-only OperationHistoryService. Like ip-history-api it reuses
// the main transport and error normalization.
import { createClient } from "@connectrpc/connect"
import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt"
import type { Timestamp } from "@bufbuild/protobuf/wkt"

import { call, transport } from "@/lib/api"
import {
  OperationHistoryService,
  OperationHistorySource,
  OperationOutcome,
  OperationTrigger,
  type ServerOperation as PbServerOperation,
} from "@/gen/neoline/v1/operation_history_pb"

const client = createClient(OperationHistoryService, transport)

export type OperationSource = "ip_rotation" | "ssh" | "certificate"

export type OperationOutcomeValue =
  | "in_progress"
  | "succeeded"
  | "failed"
  | "canceled"
  | "needs_attention"
  | "unknown"

export type OperationTriggerValue = "manual" | "automatic" | "approval"

export interface ServerOperation {
  source: OperationSource
  operation_id: string
  type: string
  outcome: OperationOutcomeValue
  /** The owning module's own status; empty when it was not recorded. */
  raw_status: string
  /** These three are undefined when not recorded. */
  actor?: string
  entrypoint?: string
  trigger?: OperationTriggerValue
  summary?: string
  started_at?: string
  finished_at?: string
  exit_code?: number
  previous_ip?: string
  result_ip?: string
  managed_certificate_id?: string
  primary_domain?: string
  server_inferred: boolean
}

export interface ServerOperationsPage {
  operations: ServerOperation[]
  next_page_token: string
  available_sources: OperationSource[]
}

export interface ServerOperationsQuery {
  serverId: string
  source?: OperationSource
  outcome?: OperationOutcomeValue
  /** ISO timestamps; start inclusive, end exclusive. */
  startTime?: string
  endTime?: string
  pageToken: string
}

export const OPERATION_HISTORY_PAGE_SIZE = 20

export const operationHistoryQueryKey = (query: ServerOperationsQuery) =>
  ["server-operations", query.serverId, query] as const

const sourceToProto: Record<OperationSource, OperationHistorySource> = {
  ip_rotation: OperationHistorySource.IP_ROTATION,
  ssh: OperationHistorySource.SSH,
  certificate: OperationHistorySource.CERTIFICATE,
}

const outcomeToProto: Record<OperationOutcomeValue, OperationOutcome> = {
  in_progress: OperationOutcome.IN_PROGRESS,
  succeeded: OperationOutcome.SUCCEEDED,
  failed: OperationOutcome.FAILED,
  canceled: OperationOutcome.CANCELED,
  needs_attention: OperationOutcome.NEEDS_ATTENTION,
  unknown: OperationOutcome.UNKNOWN,
}

function invert<K extends string, V extends number>(map: Record<K, V>) {
  return new Map(Object.entries(map).map(([key, value]) => [value as V, key as K]))
}

const sourceFromProto = invert(sourceToProto)
const outcomeFromProto = invert(outcomeToProto)
const triggerFromProto = new Map<OperationTrigger, OperationTriggerValue>([
  [OperationTrigger.MANUAL, "manual"],
  [OperationTrigger.AUTOMATIC, "automatic"],
  [OperationTrigger.APPROVAL, "approval"],
])

function iso(ts?: Timestamp): string | undefined {
  return ts ? timestampDate(ts).toISOString() : undefined
}

function operationFromProto(op: PbServerOperation): ServerOperation[] {
  const source = sourceFromProto.get(op.source)
  // A source this build does not know cannot be labelled honestly, so skip it.
  if (!source) return []
  return [
    {
      source,
      operation_id: op.operationId,
      type: op.type,
      outcome: outcomeFromProto.get(op.outcome) ?? "unknown",
      raw_status: op.rawStatus,
      actor: op.actor || undefined,
      entrypoint: op.entrypoint || undefined,
      trigger: triggerFromProto.get(op.trigger),
      summary: op.summary || undefined,
      started_at: iso(op.startedAt),
      finished_at: iso(op.finishedAt),
      exit_code: op.exitCode,
      previous_ip: op.previousIp || undefined,
      result_ip: op.resultIp || undefined,
      managed_certificate_id: op.managedCertificateId || undefined,
      primary_domain: op.primaryDomain || undefined,
      server_inferred: op.serverInferred,
    },
  ]
}

export function listServerOperations(
  query: ServerOperationsQuery
): Promise<ServerOperationsPage> {
  return call(async () => {
    const res = await client.listServerOperations({
      serverId: query.serverId,
      sources: query.source ? [sourceToProto[query.source]] : [],
      outcomes: query.outcome ? [outcomeToProto[query.outcome]] : [],
      startTime: query.startTime
        ? timestampFromDate(new Date(query.startTime))
        : undefined,
      endTime: query.endTime
        ? timestampFromDate(new Date(query.endTime))
        : undefined,
      pageSize: OPERATION_HISTORY_PAGE_SIZE,
      pageToken: query.pageToken,
    })
    return {
      operations: res.operations.flatMap(operationFromProto),
      next_page_token: res.nextPageToken,
      available_sources: res.availableSources.flatMap(
        (source) => sourceFromProto.get(source) ?? []
      ),
    }
  })
}
