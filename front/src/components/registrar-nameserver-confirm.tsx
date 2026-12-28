import { AlertTriangle, ArrowRight, GitCompare, ShieldAlert } from "lucide-react"

import type { RegistrarNameserverChangePlan } from "@/lib/registrar-api"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

// RegistrarNameserverConfirmDialog is the gate every nameserver write passes
// through.
//
// It shows the domain, both complete sets, and the exact entries added and
// removed. The point is that an operator can answer "what will change, and where"
// from this dialog alone: a confirmation that only says "are you sure" moves the
// risk to the operator's memory, and a nameserver change is the change that takes
// a domain offline if it is wrong.
export function RegistrarNameserverConfirmDialog({
  open,
  onOpenChange,
  plan,
  accountName,
  pending,
  onConfirm,
  onCancel,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  plan?: RegistrarNameserverChangePlan
  accountName?: string
  pending?: boolean
  onConfirm: () => void
  onCancel: () => void
}) {
  const blocked = Boolean(plan?.no_change)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>确认修改 Nameserver</DialogTitle>
          <DialogDescription>
            提交后会直接修改注册商侧的域名委派，并重新读取核对。此操作不影响 A、AAAA、CNAME
            等解析记录。
          </DialogDescription>
        </DialogHeader>

        {plan ? (
          <div className="flex flex-col gap-4">
            <div className="flex flex-col gap-1">
              <span className="text-muted-foreground text-xs">目标</span>
              <span className="font-mono text-sm break-all">
                {plan.domain}
                {accountName ? (
                  <span className="text-muted-foreground"> · {accountName}</span>
                ) : null}
              </span>
            </div>

            {blocked ? (
              <div className="flex flex-col gap-1.5 rounded-md bg-destructive/10 px-3 py-2 text-sm">
                <span className="text-destructive flex items-center gap-1.5 font-medium">
                  <AlertTriangle className="size-4" />
                  无法提交：目标与当前一致
                </span>
                <span className="text-destructive text-xs">
                  当前 Nameserver 已经等于目标值，提交不会产生任何修改。
                </span>
              </div>
            ) : (
              <div className="flex flex-col gap-2">
                <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                  <GitCompare className="size-3.5" />
                  差异（注册商按无序集合保存，顺序不代表优先级）
                </span>
                <div className="flex flex-col divide-y rounded-md border">
                  {plan.added.map((ns) => (
                    <div key={`add-${ns}`} className="flex items-center gap-2 px-3 py-2 font-mono text-xs">
                      <span className="w-12 shrink-0 text-emerald-600 dark:text-emerald-400">新增</span>
                      <span className="break-all">{ns}</span>
                    </div>
                  ))}
                  {plan.removed.map((ns) => (
                    <div key={`del-${ns}`} className="flex items-center gap-2 px-3 py-2 font-mono text-xs">
                      <span className="text-destructive w-12 shrink-0">移除</span>
                      <span className="break-all line-through">{ns}</span>
                    </div>
                  ))}
                  {plan.added.length === 0 && plan.removed.length === 0 ? (
                    <div className="text-muted-foreground px-3 py-2 text-xs">没有差异</div>
                  ) : null}
                </div>
              </div>
            )}

            <div className="grid gap-3 sm:grid-cols-2">
              <NameserverSet title="当前" values={plan.current_nameservers} />
              <NameserverSet title="提交后" values={plan.desired_nameservers} emphasis />
            </div>

            {plan.warnings.length > 0 ? (
              <div className="flex flex-col gap-1.5 rounded-md bg-amber-500/10 px-3 py-2 text-sm text-amber-700 dark:text-amber-400">
                <span className="flex items-center gap-1.5 font-medium">
                  <ShieldAlert className="size-4" />
                  风险提示
                </span>
                <ul className="ml-4 list-disc text-xs">
                  {plan.warnings.map((warning) => (
                    <li key={warning}>{warning}</li>
                  ))}
                </ul>
              </div>
            ) : null}

            <p className="text-muted-foreground text-xs">
              这份确认绑定当前域名、双方 Nameserver 集合与发起人，{plan.expires_at ? "并会在过期后失效；" : ""}
              如果注册商侧的 Nameserver 在此期间被他人改动，回读结果会与目标不一致并被明确报告，而不会被当作成功。
            </p>
          </div>
        ) : (
          <div className="text-muted-foreground py-6 text-center text-sm">正在准备变更…</div>
        )}

        <DialogFooter>
          <Button variant="outline" onClick={onCancel} disabled={pending}>
            取消，不写入
          </Button>
          <Button onClick={onConfirm} disabled={!plan || blocked || pending}>
            {pending ? "提交中…" : "确认提交"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function NameserverSet({
  title,
  values,
  emphasis,
}: {
  title: string
  values: string[]
  emphasis?: boolean
}) {
  return (
    <div className="flex flex-col gap-1.5 rounded-md border px-3 py-2">
      <span className="text-muted-foreground text-xs">{title}</span>
      {values.length === 0 ? (
        <span className="text-muted-foreground text-xs">（空）</span>
      ) : (
        <ol className="flex flex-col gap-0.5 font-mono text-xs">
          {values.map((ns, index) => (
            <li key={ns} className="flex items-center gap-1.5 break-all">
              <span className="text-muted-foreground w-3 shrink-0 text-right">{index + 1}</span>
              <span className={emphasis ? "font-medium" : undefined}>{ns}</span>
            </li>
          ))}
        </ol>
      )}
    </div>
  )
}

// OutcomeCallout renders the result of a submitted change. It is exported so the
// page and any future surface render the same words for the same outcome.
export function OutcomeCallout({
  tone,
  title,
  children,
}: {
  tone: "success" | "warning" | "danger" | "muted"
  title: string
  children?: React.ReactNode
}) {
  const toneClass =
    tone === "success"
      ? "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
      : tone === "warning"
        ? "bg-amber-500/10 text-amber-700 dark:text-amber-400"
        : tone === "danger"
          ? "bg-destructive/10 text-destructive"
          : "bg-muted text-muted-foreground"
  return (
    <div className={`flex flex-col gap-1 rounded-md px-3 py-2 text-sm ${toneClass}`}>
      <span className="flex items-center gap-1.5 font-medium">
        <ArrowRight className="size-4" />
        {title}
      </span>
      {children ? <div className="text-xs">{children}</div> : null}
    </div>
  )
}
