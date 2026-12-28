import { useId, useRef, useState, type FormEvent, type ReactNode } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  AlertTriangle,
  CheckCircle2,
  CircleDashed,
  CircleSlash,
  Loader2,
  XCircle,
} from "lucide-react"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import {
  Ack,
  Mode,
  Recovery,
  Status,
  assignmentLabels,
  checkLabels,
  codeLabel,
  getChangeSettings,
  inFlight,
  instanceLabels,
  isoTime,
  listChanges,
  modeLabels,
  phaseLabels,
  preflightChange,
  recoverChange,
  statusText,
  submitChange,
  writeLabels,
  writeStateLabels,
  type CloudSigmaChange,
  type CloudSigmaChangePlan,
  type CloudSigmaChangeSettings,
} from "@/lib/cloudsigma-change-api"
import { formatTime } from "@/lib/format"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"

const message = (err: unknown, fallback: string) =>
  err instanceof ApiError ? err.message : fallback

/**
 * Controlled address change of a CloudSigma instance. Renders nothing for a
 * server with neither a CloudSigma binding nor an open change.
 */
export function CloudSigmaChangePanel({ serverId }: { serverId: string }) {
  const queryClient = useQueryClient()
  const settingsQuery = useQuery({
    queryKey: ["cloudsigma-change-settings", serverId],
    queryFn: () => getChangeSettings(serverId),
  })
  const settings = settingsQuery.data
  const changesQuery = useQuery({
    queryKey: ["cloudsigma-changes", serverId],
    queryFn: () => listChanges(serverId),
    refetchInterval: (query) => (query.state.data?.some(inFlight) ? 3000 : false),
  })

  if (settingsQuery.isError) {
    return (
      <Notice tone="error">
        CloudSigma 换 IP 状态加载失败：{message(settingsQuery.error, "未知错误")}
      </Notice>
    )
  }
  const changes = changesQuery.data ?? []
  const current = changes.find(inFlight)
  // An open change stays visible after its binding is removed: the instance may
  // be down.
  if (!settings || (!settings.configured && !current)) return null

  const refresh = () =>
    queryClient.invalidateQueries({ queryKey: ["cloudsigma-changes", serverId] })

  return (
    <section aria-label="CloudSigma 受控换 IP" className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle className="text-base">CloudSigma 受控换 IP</CardTitle>
        </CardHeader>
        <CardContent>
          {changesQuery.isPending ? (
            <p className="text-muted-foreground text-sm">加载中…</p>
          ) : changesQuery.isError ? (
            <Notice tone="error">加载失败：{message(changesQuery.error, "未知错误")}</Notice>
          ) : current ? (
            <CurrentChange change={current} onChanged={refresh} />
          ) : (
            <ChangeForm serverId={serverId} settings={settings} onSubmitted={refresh} />
          )}
        </CardContent>
      </Card>
      {changes.some((change) => !inFlight(change)) && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">CloudSigma 换 IP 记录</CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="divide-hairline divide-y">
              {changes
                .filter((change) => !inFlight(change))
                .map((change) => (
                  <li key={change.operationId} className="py-3 first:pt-0 last:pb-0">
                    <FinishedChange change={change} />
                  </li>
                ))}
            </ul>
          </CardContent>
        </Card>
      )}
    </section>
  )
}

function ChangeForm({
  serverId,
  settings,
  onSubmitted,
}: {
  serverId: string
  settings: CloudSigmaChangeSettings
  onSubmitted: () => void
}) {
  const id = useId()
  const [mode, setMode] = useState(Mode.RENEW_DYNAMIC)
  const [targetIp, setTargetIp] = useState("")
  const preflight = useMutation({
    mutationFn: () =>
      preflightChange({
        serverId,
        mode,
        targetIp: mode === Mode.SWITCH_STATIC ? targetIp.trim() : "",
      }),
  })
  const plan = preflight.data

  return (
    <div className="flex flex-col gap-4">
      {!settings.changeEnabled && (
        <Notice>该实例目前只开放只读：可以预检，不能发起换 IP。</Notice>
      )}
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          preflight.mutate()
        }}
      >
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-2 text-sm font-medium">方式</legend>
          {[Mode.RENEW_DYNAMIC, Mode.SWITCH_STATIC].map((value) => (
            <label key={value} className="flex items-start gap-2 text-sm">
              <input
                type="radio"
                name={`${id}-mode`}
                className="accent-primary mt-1"
                checked={mode === value}
                onChange={() => {
                  setMode(value)
                  preflight.reset()
                }}
              />
              <span>
                {modeLabels[value]}
                <span className="text-muted-foreground block text-xs">
                  {value === Mode.RENEW_DYNAMIC
                    ? "地址由 CloudSigma 在开机时分配，可能还是原来的地址。"
                    : "只能用账号已订阅且空闲的地址，不会购买新地址。"}
                </span>
              </span>
            </label>
          ))}
        </fieldset>
        {mode === Mode.SWITCH_STATIC && (
          <div className="flex max-w-xs flex-col gap-1.5">
            <Label htmlFor={`${id}-target`}>目标公网 IPv4</Label>
            <Input
              id={`${id}-target`}
              value={targetIp}
              required
              inputMode="decimal"
              autoComplete="off"
              className="font-mono"
              onChange={(event) => {
                setTargetIp(event.target.value)
                preflight.reset()
              }}
            />
          </div>
        )}
        <div>
          <Button type="submit" variant="outline" disabled={preflight.isPending}>
            {preflight.isPending ? "预检中…" : "预检（只读）"}
          </Button>
        </div>
      </form>
      <div role="status" className="flex flex-col gap-4 empty:hidden">
        {preflight.isError && (
          <Notice tone="error">预检失败：{message(preflight.error, "未知错误")}</Notice>
        )}
        {plan && plan.blocks.length > 0 && <Blocked plan={plan} />}
      </div>
      {plan && plan.blocks.length === 0 && (
        <Confirm
          key={preflight.submittedAt}
          serverId={serverId}
          mode={mode}
          targetIp={mode === Mode.SWITCH_STATIC ? targetIp.trim() : ""}
          plan={plan}
          onSubmitted={onSubmitted}
        />
      )}
    </div>
  )
}

function Blocked({ plan }: { plan: CloudSigmaChangePlan }) {
  return (
    <Notice tone="warning">
      <p className="font-medium">现在不能换 IP</p>
      <ul className="mt-1 list-disc pl-5">
        {plan.blocks.map((code) => (
          <li key={code}>
            {codeLabel(code)}
            {code === "preflight_blocked" && plan.preflightReasons.length > 0 && (
              <>：{plan.preflightReasons.map(codeLabel).join("、")}</>
            )}
          </li>
        ))}
      </ul>
      <div className="mt-3">
        <PlanFacts plan={plan} />
      </div>
    </Notice>
  )
}

function PlanFacts({ plan }: { plan: CloudSigmaChangePlan }) {
  const { settings, target } = plan
  const eligible = plan.blocks.length === 0
  return (
    <Facts
      items={[
        ["当前公网 IPv4", plan.currentIp || "读不到"],
        ["分配方式", assignmentLabels[plan.assignmentMode] ?? plan.assignmentMode],
        ["实例状态", instanceLabels[plan.instanceStatus] ?? (plan.instanceStatus || "读不到")],
        target && [
          "目标地址",
          `${target.ipv4}（${target.owned ? "已持有" : "未持有"}${
            target.subscriptionEnds
              ? `，订阅到 ${formatTime(target.subscriptionEnds)}${target.autoRenew ? "，自动续订" : ""}`
              : ""
          }）`,
        ],
        eligible ? ["换后验证 DDNS", settings?.ddnsHostname || "未配置，不验证"] : undefined,
        eligible ? ["换后验证实例证书", settings?.tlsEndpoint || "未配置，不验证"] : undefined,
        eligible ? ["换后验证业务 HTTPS", settings?.verifyHttpsHost || "未配置，不验证"] : undefined,
      ]}
    />
  )
}

function Confirm({
  serverId,
  mode,
  targetIp,
  plan,
  onSubmitted,
}: {
  serverId: string
  mode: Mode
  targetIp: string
  plan: CloudSigmaChangePlan
  onSubmitted: () => void
}) {
  const id = useId()
  const [accepted, setAccepted] = useState<Ack[]>([])
  const [missing, setMissing] = useState(false)
  const [windowMinutes, setWindowMinutes] = useState(30)
  const [reason, setReason] = useState("")
  const [idempotencyKey] = useState(() => crypto.randomUUID())
  const fieldset = useRef<HTMLFieldSetElement>(null)
  const canRollBack = plan.rollback?.state === "available"

  const submit = useMutation({
    mutationFn: () =>
      submitChange({
        serverId,
        mode,
        targetIp,
        expectedCurrentIp: plan.currentIp,
        idempotencyKey,
        acknowledgements: accepted,
        windowSeconds: windowMinutes * 60,
        reason: reason.trim(),
      }),
    onSuccess: () => {
      toast.success("已提交，实例即将正常关机")
      onSubmitted()
    },
  })

  const statements: Partial<Record<Ack, string>> = {
    [Ack.DOWNTIME]: "实例会停机，业务中断，直到重新开机并恢复。",
    [Ack.COST]: "我已核对费用。FishOps 不会购买地址，但无法读取停机和重启对账单的影响。",
    [Ack.ROLLBACK_LIMITS]: canRollBack
      ? "原地址现在仍由账号持有，换后可以再次发起切换换回；订阅一旦失效就换不回来。"
      : `换后不能换回原地址 ${plan.currentIp}（${codeLabel(plan.rollback?.reason ?? "")}）。`,
    [Ack.OUT_OF_BAND_ACCESS]: "我现在能登录 CloudSigma 控制台，必要时可以手动开机或打开 VNC。",
  }

  const onSubmit = (event: FormEvent) => {
    event.preventDefault()
    const first = plan.requiredAcknowledgements.findIndex((ack) => !accepted.includes(ack))
    setMissing(first >= 0)
    if (first >= 0) {
      fieldset.current?.querySelectorAll("input")[first]?.focus()
      return
    }
    submit.mutate()
  }

  return (
    <form
      onSubmit={onSubmit}
      aria-label="确认换 IP"
      className="bg-muted/40 flex flex-col gap-4 rounded-xl p-4"
    >
      <p className="flex items-center gap-2 text-sm font-medium">
        <CheckCircle2 className="size-4 shrink-0" aria-hidden />
        预检通过。这不是授权，提交时会重新检查一遍。
      </p>
      <PlanFacts plan={plan} />
      <fieldset
        ref={fieldset}
        aria-describedby={missing ? `${id}-missing` : undefined}
        className="flex flex-col gap-2"
      >
        <legend className="mb-2 text-sm font-medium">逐项确认</legend>
        {plan.requiredAcknowledgements.map((ack) => (
          <label key={ack} className="flex items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="accent-primary mt-1"
              checked={accepted.includes(ack)}
              aria-invalid={missing && !accepted.includes(ack)}
              onChange={(event) =>
                setAccepted((now) =>
                  event.target.checked ? [...now, ack] : now.filter((other) => other !== ack)
                )
              }
            />
            <span>{statements[ack] ?? `确认项 ${ack}`}</span>
          </label>
        ))}
        {missing && (
          <p id={`${id}-missing`} role="alert" className="text-destructive text-sm">
            还有未确认的项目。
          </p>
        )}
      </fieldset>
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={`${id}-window`}>维护窗口（分钟，5–240，从现在起）</Label>
          <Input
            id={`${id}-window`}
            type="number"
            min={5}
            max={240}
            required
            value={windowMinutes || ""}
            aria-describedby={`${id}-window-help`}
            onChange={(event) => setWindowMinutes(Number(event.target.value))}
          />
          <p id={`${id}-window-help`} className="text-muted-foreground text-xs">
            过期后不再关机或改地址；已停机的实例仍会开机。
          </p>
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={`${id}-reason`}>原因（可选）</Label>
          <Input
            id={`${id}-reason`}
            value={reason}
            maxLength={200}
            onChange={(event) => setReason(event.target.value)}
          />
        </div>
      </div>
      {submit.isError && (
        <Notice tone="error">提交失败：{message(submit.error, "未知错误")}</Notice>
      )}
      <div>
        <Button type="submit" variant="destructive" disabled={submit.isPending}>
          {submit.isPending ? "提交中…" : "停机并换 IP"}
        </Button>
      </div>
    </form>
  )
}

function CurrentChange({
  change,
  onChanged,
}: {
  change: CloudSigmaChange
  onChanged: () => void
}) {
  const [confirming, setConfirming] = useState<Recovery>()
  const attention = change.status === Status.NEEDS_ATTENTION
  const recover = useMutation({
    mutationFn: (action: Recovery) =>
      recoverChange({ serverId: change.serverId, operationId: change.operationId, action }),
    onSuccess: () => {
      setConfirming(undefined)
      onChanged()
    },
    onError: (err) => {
      setConfirming(undefined)
      toast.error(message(err, "操作失败"))
      onChanged()
    },
  })
  const stopped = change.instanceStatus === "stopped"

  return (
    <div className="flex flex-col gap-4">
      <div role="status" className="flex flex-wrap items-center gap-2 text-sm">
        {attention ? (
          <AlertTriangle className="text-destructive size-4" aria-hidden />
        ) : (
          <Loader2 className="size-4 animate-spin motion-reduce:animate-none" aria-hidden />
        )}
        <span className="font-medium">{statusText(change)}</span>
        <span className="text-muted-foreground">{phaseLabels[change.phase] ?? change.phase}</span>
      </div>
      {attention && (
        <Notice tone={stopped ? "error" : "warning"}>
          <p className="font-medium">{codeLabel(change.code)}</p>
          <p className="mt-1">{attentionAdvice(change)}</p>
        </Notice>
      )}
      <Facts
        items={[
          ["方式", modeLabels[change.mode] ?? "未知"],
          ["地址", addressText(change)],
          [
            "实例状态",
            `${instanceLabels[change.instanceStatus] ?? (change.instanceStatus || "未知")}（${formatTime(isoTime(change.observedAt))} 读取）`,
          ],
          ["维护窗口至", formatTime(isoTime(change.authorizedUntil))],
          ["发起人", change.actor],
          change.reason ? ["原因", change.reason] : undefined,
        ]}
      />
      <Requests change={change} />
      <Checks change={change} />
      {attention && (
        <div className="flex flex-wrap gap-2">
          {change.canStart && (
            <Button type="button" onClick={() => setConfirming(Recovery.START)}>
              再启动一次
            </Button>
          )}
          <Button type="button" variant="outline" onClick={() => setConfirming(Recovery.CLOSE)}>
            结束这次操作
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={confirming !== undefined}
        onOpenChange={(open) => !open && setConfirming(undefined)}
        title={confirming === Recovery.START ? "再启动一次实例？" : "结束这次操作？"}
        description={
          confirming === Recovery.START
            ? change.code === "definition_changed"
              ? "实例的网卡或磁盘和发起时不同。请先在 CloudSigma 控制台核对，启动即表示接受当前配置。"
              : "会先确认实例仍处于停机状态，再发送一次启动请求。"
            : stopped
              ? "实例目前停机。结束后 FishOps 不会再启动它，需要你在 CloudSigma 控制台处理。"
              : "结束后 FishOps 不再跟踪这台实例。如果它之后才关机，不会自动开机。"
        }
        confirmText={confirming === Recovery.START ? "启动" : "结束"}
        pending={recover.isPending}
        onConfirm={() => confirming !== undefined && recover.mutate(confirming)}
      />
    </div>
  )
}

function attentionAdvice(change: CloudSigmaChange): string {
  if (change.phase === "await_stopped") {
    return "实例没有被强制断电。可以在 CloudSigma 控制台或系统内完成关机，之后流程会自动继续；也可以结束这次操作。"
  }
  if (change.code === "start_rejected" || change.code === "start_not_sent") {
    return "实例目前停机。FishOps 每 30 秒会再试一次；请到 CloudSigma 控制台查看原因，也可以直接在那里开机。"
  }
  if (change.canStart) {
    return "实例目前停机。可以在这里再启动一次，或在 CloudSigma 控制台开机，之后会自动继续验证。"
  }
  return "FishOps 仍在定期读取实例状态，恢复后会自动继续。请到 CloudSigma 控制台核实。"
}

function FinishedChange({ change }: { change: CloudSigmaChange }) {
  const good = change.status === Status.SUCCEEDED || change.status === Status.UNCHANGED
  return (
    <div className="flex flex-col gap-2 text-sm">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <Badge
          variant={
            good ? "secondary" : change.status === Status.SERVICE_UNRECOVERED ? "destructive" : "outline"
          }
        >
          {statusText(change)}
        </Badge>
        <span className="font-mono text-xs">{addressText(change)}</span>
        <span className="text-muted-foreground text-xs">
          {formatTime(isoTime(change.createdAt))} · {change.actor}
          {change.closedBy && ` · 由 ${change.closedBy} 结束`}
        </span>
      </div>
      {change.code && <p>{codeLabel(change.code)}</p>}
      {change.status !== Status.ABORTED && <Checks change={change} />}
      {change.rollback && change.rollback.state !== "not_needed" && (
        <p className="text-muted-foreground text-xs">
          {change.rollback.state === "available" ? "原地址可以换回" : "不能保证换回原地址"}：
          {codeLabel(change.rollback.reason)}（{formatTime(isoTime(change.rollback.checkedAt))} 核实）
        </p>
      )}
      <details className="text-xs">
        <summary className="text-muted-foreground cursor-pointer">请求记录</summary>
        <div className="mt-2">
          <Requests change={change} />
        </div>
      </details>
    </div>
  )
}

function addressText(change: CloudSigmaChange): string {
  if (change.resultIp && change.addressOutcome === "unchanged") return `${change.previousIp}（未变）`
  const next = change.resultIp || change.targetIp
  return next ? `${change.previousIp} → ${next}${change.resultIp ? "" : "（目标）"}` : change.previousIp
}

function Requests({ change }: { change: CloudSigmaChange }) {
  return (
    <div className="flex flex-col gap-1 text-sm">
      <p className="text-muted-foreground text-xs">发给 CloudSigma 的请求</p>
      <ol className="flex flex-col gap-1">
        {change.writes.map((write, index) => (
          <li key={index} className="flex flex-wrap gap-x-2">
            <span>{writeLabels[write.kind] ?? write.kind}</span>
            <span className="text-muted-foreground">
              {writeStateLabels[write.state] ?? write.state}
              {write.httpStatus > 0 && `（HTTP ${write.httpStatus}）`}
              {write.attempts > 1 && ` · 共 ${write.attempts} 次`}
              {write.dispatchedAt && ` · ${formatTime(isoTime(write.dispatchedAt))}`}
              {write.reason && ` · ${codeLabel(write.reason)}`}
              {write.authorizedBy !== change.actor && ` · 由 ${write.authorizedBy} 授权`}
            </span>
          </li>
        ))}
      </ol>
    </div>
  )
}

function Checks({ change }: { change: CloudSigmaChange }) {
  return (
    <ul aria-label="验证结果" className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
      {change.checks.map((check) => {
        const unchanged = check.kind === "address" && change.addressOutcome === "unchanged"
        const [Icon, text, tone] =
          check.state === "passed"
            ? [CheckCircle2, check.kind === "address" ? "已更换" : "正常", ""]
            : check.state === "failed" && unchanged
              ? [CircleSlash, "未变", ""]
              : check.state === "failed"
                ? [XCircle, "未通过", "text-destructive"]
                : check.state === "not_configured"
                  ? [CircleSlash, "未配置，未验证", "text-muted-foreground"]
                  : [CircleDashed, "未验证", "text-muted-foreground"]
        return (
          <li key={check.kind} className={`flex items-center gap-1 ${tone}`}>
            <Icon className="size-4 shrink-0" aria-hidden />
            {checkLabels[check.kind] ?? check.kind}：{text}
          </li>
        )
      })}
    </ul>
  )
}

function Facts({ items }: { items: ([string, string] | undefined)[] }) {
  return (
    <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-2">
      {items.map(
        (item) =>
          item && (
            <div key={item[0]} className="min-w-0">
              <dt className="text-muted-foreground text-xs">{item[0]}</dt>
              <dd className="wrap-anywhere">{item[1]}</dd>
            </div>
          )
      )}
    </dl>
  )
}

function Notice({
  tone = "info",
  children,
}: {
  tone?: "info" | "warning" | "error"
  children: ReactNode
}) {
  const tones = {
    info: "bg-muted text-foreground",
    warning: "bg-amber-500/10 text-foreground",
    error: "bg-destructive/10 text-foreground",
  }
  return (
    <div className={`flex gap-2 rounded-xl p-3 text-sm ${tones[tone]}`}>
      {tone !== "info" && <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />}
      <div className="min-w-0 flex-1">{children}</div>
    </div>
  )
}
