// Display vocabulary for registrar nameserver delegation.
//
// The outcome labels are the heart of this module. Six outcomes exist because an
// operator's next action differs for each, and collapsing them would let "the
// registrar accepted the call" read as "the change is live".
import type {
  RegistrarChangeOutcome,
  RegistrarFailureKindValue,
} from "./registrar-api"

export const outcomeLabels: Record<RegistrarChangeOutcome, string> = {
  applied: "已生效（回读一致）",
  applied_readback_mismatch: "已受理，但回读不一致",
  apply_failed: "提交失败",
  readback_failed: "已提交，回读失败",
  unconfirmed: "结果未确认",
  no_change: "无需变更",
  unspecified: "未知",
}

export const outcomeDescriptions: Record<RegistrarChangeOutcome, string> = {
  applied: "注册商已接受修改，且重新读取到的 Nameserver 与目标一致。",
  applied_readback_mismatch:
    "注册商已接受修改，但重新读取到的 Nameserver 与目标不同。注册商的 NS 列表是无序集合，也可能是注册局尚未生效；请核对后再决定是否重试。",
  apply_failed: "注册商拒绝了这次修改，域名 Nameserver 未变化。",
  readback_failed: "修改已提交，但随后读取失败，当前实际状态未知。请重新读取后再操作。",
  unconfirmed: "提交结果不明确，且回读也失败，无法判断是否已生效。",
  no_change: "目标 Nameserver 与当前一致，未提交任何修改。",
  unspecified: "未返回结果。",
}

export function outcomeIsSuccess(outcome: RegistrarChangeOutcome): boolean {
  return outcome === "applied" || outcome === "no_change"
}

export function outcomeIsUnknown(outcome: RegistrarChangeOutcome): boolean {
  return (
    outcome === "readback_failed" ||
    outcome === "unconfirmed" ||
    outcome === "applied_readback_mismatch"
  )
}

export const failureKindLabels: Record<RegistrarFailureKindValue, string> = {
  authentication: "凭据无效",
  permission: "权限不足",
  not_found: "域名不在该账户",
  rate_limited: "触发限流",
  network: "网络异常",
  upstream: "注册商返回错误",
  invalid_response: "响应无法解析",
  unspecified: "未知",
}

export const failureKindHints: Record<RegistrarFailureKindValue, string> = {
  authentication:
    "API Key 或 Secret 被拒绝。请在 Porkbun 的 API Access 中确认 Key 未被删除或轮换，并重新保存。",
  permission:
    "Key 有效但没有执行该操作的权限。需要 read 与 domains 权限，且该域名需开启 API Access。",
  not_found: "该域名不在这个 Porkbun 账户下，或 Key 被限制到其他域名。",
  rate_limited: "Porkbun 的请求频率限制已触发，请稍后重试。",
  network: "无法连接 Porkbun，请检查 FishOps 所在网络的出站访问与 DNS。",
  upstream: "Porkbun 返回了错误。请稍后重试，并核对域名在 Porkbun 控制台中的状态。",
  invalid_response: "Porkbun 的响应无法解析，可能是接口变更或中间设备干扰。",
  unspecified: "",
}

/** Bounded so a rendered list cannot grow without limit. */
export const MAX_NAMESERVERS = 12
export const MIN_NAMESERVERS = 2

const hostnamePattern = /^(?=.{1,253}$)(?!-)[a-z0-9-]{1,63}(?<!-)(\.(?!-)[a-z0-9-]{1,63}(?<!-))+$/i

/**
 * validateNameservers mirrors the server's rules so a typo is caught before a
 * request is made. The server repeats every check: this is convenience, not the
 * guarantee.
 */
export function validateNameservers(input: string[]): string[] {
  const errors: string[] = []
  const cleaned = input.map((ns) => ns.trim().toLowerCase().replace(/\.$/, ""))
  const seen = new Set<string>()
  for (const ns of cleaned) {
    if (ns === "") continue
    if (!hostnamePattern.test(ns)) {
      errors.push(`「${ns}」不是合法的 Nameserver 主机名。`)
      continue
    }
    if (seen.has(ns)) {
      errors.push(`「${ns}」重复。`)
      continue
    }
    seen.add(ns)
  }
  const nonEmpty = cleaned.filter((ns) => ns !== "")
  if (nonEmpty.length > 0 && nonEmpty.length < MIN_NAMESERVERS) {
    errors.push(`至少需要 ${MIN_NAMESERVERS} 个 Nameserver，否则域名无法解析。`)
  }
  if (nonEmpty.length > MAX_NAMESERVERS) {
    errors.push(`最多允许 ${MAX_NAMESERVERS} 个 Nameserver。`)
  }
  return errors
}

export function normalizeNameservers(input: string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of input) {
    const ns = raw.trim().toLowerCase().replace(/\.$/, "")
    if (ns === "" || seen.has(ns)) continue
    seen.add(ns)
    out.push(ns)
  }
  return out.sort()
}

/** Set difference for the confirmation dialog, sorted for a stable render. */
export function diffNameservers(current: string[], desired: string[]) {
  const currentSet = new Set(normalizeNameservers(current))
  const desiredSet = new Set(normalizeNameservers(desired))
  const added = [...desiredSet].filter((ns) => !currentSet.has(ns)).sort()
  const removed = [...currentSet].filter((ns) => !desiredSet.has(ns)).sort()
  return { added, removed }
}

export function setsEqual(a: string[], b: string[]): boolean {
  const as = normalizeNameservers(a)
  const bs = normalizeNameservers(b)
  return as.length === bs.length && as.every((ns, i) => ns === bs[i])
}
