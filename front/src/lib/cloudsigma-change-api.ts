// Client for the admin-only CloudSigmaChangeService, with the Chinese wording of
// its codes. An unknown code is shown as it is.
import { createClient } from "@connectrpc/connect"
import { timestampDate } from "@bufbuild/protobuf/wkt"
import type { Timestamp } from "@bufbuild/protobuf/wkt"

import { call, transport } from "@/lib/api"
import {
  CloudSigmaChangeAcknowledgement as Ack,
  CloudSigmaChangeMode as Mode,
  CloudSigmaChangeRecovery as Recovery,
  CloudSigmaChangeService,
  CloudSigmaChangeStatus as Status,
  type CloudSigmaChange,
  type CloudSigmaChangePlan,
  type CloudSigmaChangeSettings,
} from "@/gen/neoline/v1/cloudsigma_change_pb"

export { Ack, Mode, Recovery, Status }
export type { CloudSigmaChange, CloudSigmaChangePlan, CloudSigmaChangeSettings }

const client = createClient(CloudSigmaChangeService, transport)

export const getChangeSettings = (serverId: string) =>
  call(async () => (await client.getCloudSigmaChangeSettings({ serverId })).settings)

export const listChanges = (serverId: string) =>
  call(async () => (await client.listCloudSigmaChanges({ serverId, pageSize: 10 })).changes)

export const preflightChange = (request: { serverId: string; mode: Mode; targetIp: string }) =>
  call(async () => (await client.preflightCloudSigmaChange(request)).plan)

export const submitChange = (request: {
  serverId: string
  mode: Mode
  targetIp: string
  expectedCurrentIp: string
  idempotencyKey: string
  acknowledgements: Ack[]
  windowSeconds: number
  reason: string
}) => call(() => client.submitCloudSigmaChange(request))

export const recoverChange = (request: {
  serverId: string
  operationId: string
  action: Recovery
}) => call(() => client.recoverCloudSigmaChange(request))

export const isoTime = (ts?: Timestamp) => (ts ? timestampDate(ts).toISOString() : undefined)

export const inFlight = (change: CloudSigmaChange) =>
  change.status === Status.RUNNING || change.status === Status.NEEDS_ATTENTION

export const modeLabels: Partial<Record<Mode, string>> = {
  [Mode.RENEW_DYNAMIC]: "重启并重新分配动态地址",
  [Mode.SWITCH_STATIC]: "切换到已持有的静态地址",
}

const statusLabels: Partial<Record<Status, string>> = {
  [Status.RUNNING]: "进行中",
  [Status.NEEDS_ATTENTION]: "需要人工处理",
  [Status.SUCCEEDED]: "地址已更换，检查全部通过",
  [Status.UNCHANGED]: "地址未变，检查全部通过",
  [Status.SERVICE_UNRECOVERED]: "已开机，未完全恢复",
  [Status.ABORTED]: "已中止，未动实例",
  [Status.CLOSED]: "已人工关闭",
}

/** Without a configured check, a finished change proves only the address. */
export function statusText(change: CloudSigmaChange): string {
  const checked = change.checks.some(
    (check) => check.kind !== "address" && check.state !== "not_configured"
  )
  if (!checked && change.status === Status.SUCCEEDED) return "地址已更换，业务未验证"
  if (!checked && change.status === Status.UNCHANGED) return "已开机，地址未变，业务未验证"
  return statusLabels[change.status] ?? "未知"
}

export const phaseLabels: Record<string, string> = {
  shutdown: "停机前复核",
  await_stopped: "等待正常关机",
  assign: "修改网卡地址",
  await_assigned: "回读确认地址设置",
  start: "启动实例",
  await_running: "等待实例运行",
  verify: "逐项验证",
  done: "已结束",
}

export const writeLabels: Record<string, string> = {
  shutdown: "正常关机",
  assign: "修改网卡地址",
  start: "启动",
}

export const writeStateLabels: Record<string, string> = {
  pending: "未发送",
  dispatching: "正在发送",
  accepted: "已受理",
  rejected: "被拒绝",
  not_sent: "未送达",
  unknown: "结果不明，不重发",
  skipped: "已跳过",
}

export const checkLabels: Record<string, string> = {
  address: "公网 IP",
  ddns: "DDNS",
  tls: "实例证书",
  service: "业务 HTTPS",
}

export const instanceLabels: Record<string, string> = {
  running: "运行中",
  stopped: "已停机",
  stopping: "正在关机",
  starting: "正在启动",
}

export const assignmentLabels: Record<string, string> = {
  dhcp: "动态（开机时分配）",
  static: "静态",
  manual: "手动",
  unbound: "无公网 IPv4",
  unknown: "未知",
}

const codeLabels: Record<string, string> = {
  change_disabled: "该实例只开放了只读，绑定文件中未启用 change.enabled",
  operation_in_flight: "该实例已有进行中的换 IP",
  http_rotation_configured: "该 Server 还启用了 HTTP 换 IP，或有未结束的换 IP 操作",
  preflight_blocked: "只读预检未通过",
  instance_not_running: "实例当前不在运行",
  address_not_dynamic: "当前不是动态地址，重启不会更换",
  target_address_missing: "未填写目标地址",
  target_address_not_applicable: "动态重新分配不能指定目标地址",
  target_address_is_current: "目标就是当前地址",
  target_address_not_owned: "账号未持有该地址，或订阅已失效",
  target_address_in_use: "该地址已绑定到实例",
  nic_layout_unsupported: "实例不是恰好一张公网网卡，无法确定该改哪一张",
  upstream_unreadable: "读取 CloudSigma 失败或前后不一致",
  authorization_expired: "维护窗口已过，未继续变更",
  preconditions_changed: "复核时条件已变化",
  shutdown_rejected: "CloudSigma 拒绝了关机请求",
  shutdown_not_sent: "关机请求未送达",
  shutdown_timeout: "系统没有在时限内正常关机",
  binding_changed: "实例绑定已改变或被移除",
  assign_rejected: "CloudSigma 拒绝修改网卡，按原地址启动",
  assign_not_sent: "修改网卡的请求未送达，按原地址启动",
  assign_unconfirmed: "未能确认地址设置生效",
  target_address_lost: "停机期间目标地址不再可用，按原地址启动",
  definition_changed: "实例的网卡或磁盘和发起时不同，没有自动启动",
  already_running: "实例已在运行",
  start_rejected: "CloudSigma 拒绝启动，仍在重试",
  start_not_sent: "启动请求一直未送达，仍在重试",
  start_unconfirmed: "已请求启动，但未确认实例运行",
  stopped_after_start: "实例开机后又停机了",
  address_unreadable: "实例在运行，但读不到公网地址",
  address_unexpected: "实例的地址既不是原地址也不是目标地址",
  checks_failed: "验证时限内有检查未通过",
  dynamic_address_not_held: "动态地址停机后即归还，无法取回",
  previous_address_held: "原地址仍在订阅中且空闲",
  previous_address_not_held: "原地址的订阅已失效",
  previous_address_in_use: "原地址已绑定到其他实例",
  previous_address_unreadable: "无法确认原地址是否仍受控",
  // Reasons of the read-only preflight.
  static_assignment: "静态地址",
  manual_assignment: "手动分配地址",
  unbound: "实例未绑定公网 IPv4",
  identity_mismatch: "实例身份与绑定不符",
  ephemeral_drive: "有临时盘，停机会丢数据",
  ephemeral_unconfirmed: "无法排除临时盘",
  unauthorized: "凭据或区域被拒绝",
  incomplete_data: "数据不完整",
  unknown_mode: "地址分配方式未知",
  subscription_conflict: "订阅状态与分配方式矛盾",
  subscription_unconfirmed: "订阅状态无法确认",
  multiple_public_ipv4: "有多个公网 IPv4",
  upstream_failure: "CloudSigma 请求失败",
  malformed_response: "CloudSigma 响应无法解析",
}

export const codeLabel = (code: string) => codeLabels[code] ?? code
