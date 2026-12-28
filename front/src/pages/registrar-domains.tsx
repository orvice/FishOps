import { useEffect, useMemo, useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useSearchParams } from "react-router-dom"
import {
  AlertTriangle,
  CheckCircle2,
  Globe2,
  HelpCircle,
  Loader2,
  Plus,
  RefreshCw,
  Server,
  X,
} from "lucide-react"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import {
  registrarApi,
  registrarQueryKeys,
  type RegistrarChangeResult,
  type RegistrarDomain,
  type RegistrarNameserverChangePlan,
} from "@/lib/registrar-api"
import {
  failureKindHints,
  failureKindLabels,
  MAX_NAMESERVERS,
  MIN_NAMESERVERS,
  normalizeNameservers,
  outcomeDescriptions,
  outcomeIsSuccess,
  outcomeIsUnknown,
  outcomeLabels,
  setsEqual,
  validateNameservers,
} from "@/lib/registrar-ui"
import { useAuth } from "@/lib/auth"
import { formatTime } from "@/lib/format"
import { RegistrarNameserverConfirmDialog } from "@/components/registrar-nameserver-confirm"
import { TableSkeleton } from "@/components/table-skeleton"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { cn } from "@/lib/utils"

// The registrar domain page: pick an account, pick a domain, then read and edit
// that domain's nameserver set.
//
// The edit flow is deliberately two calls. "准备变更" reads the current set and
// stores a plan; a dialog shows the exact diff; only "确认提交" writes. Nothing is
// written if the operator cancels, and the outcome of a write is reported as one
// of six distinct results so "accepted" is never shown as "live".
export function RegistrarDomainsPage() {
  const { user } = useAuth()
  const queryClient = useQueryClient()
  const [params, setParams] = useSearchParams()
  const isAdmin = user?.role === "admin"

  const accountsQuery = useQuery({
    queryKey: registrarQueryKeys.accounts,
    queryFn: registrarApi.listAccounts,
    enabled: isAdmin,
    retry: false,
  })
  const accounts = accountsQuery.data?.accounts ?? []
  const accountId = params.get("account") ?? accounts[0]?.id ?? ""
  const selectedAccount = accounts.find((a) => a.id === accountId)

  const [search, setSearch] = useState("")

  // The account's full domain list is fetched once per account and filtered here.
  // Asking the server for each keystroke would make the list flicker and, worse,
  // a selection whose domain no longer matches the filter would vanish while the
  // panel on the right still edits it.
  const domainsQuery = useQuery({
    queryKey: registrarQueryKeys.domains(accountId),
    queryFn: () => registrarApi.listDomains(accountId),
    enabled: isAdmin && accountId !== "",
    retry: false,
  })

  const allDomains = useMemo(() => domainsQuery.data?.domains ?? [], [domainsQuery.data])
  const domains = useMemo(() => {
    const needle = search.trim().toLowerCase()
    if (!needle) return allDomains
    return allDomains.filter((d) => d.domain.toLowerCase().includes(needle))
  }, [allDomains, search])

  const domainParam = params.get("domain") ?? ""
  // The selection resolves against the full list, so opening a deep link or
  // typing a filter never leaves the right-hand panel pointing at nothing.
  const selectedDomain = allDomains.find((d) => d.domain === domainParam)

  function selectAccount(id: string) {
    const next = new URLSearchParams(params)
    next.set("account", id)
    next.delete("domain")
    setParams(next, { replace: true })
  }

  function selectDomain(domain: string) {
    const next = new URLSearchParams(params)
    next.set("account", accountId)
    next.set("domain", domain)
    setParams(next, { replace: true })
  }

  function clearDomain() {
    const next = new URLSearchParams(params)
    next.delete("domain")
    setParams(next, { replace: true })
  }

  if (!isAdmin) {
    return (
      <div className="animate-enter flex flex-col gap-6">
        <h1 className="text-2xl font-semibold">注册商域名</h1>
        <Card>
          <CardContent className="text-muted-foreground p-10 text-center text-sm">
            该功能仅限管理员使用。
          </CardContent>
        </Card>
      </div>
    )
  }

  return (
    <div className="animate-enter flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold">注册商域名</h1>
          <p className="text-muted-foreground text-sm">
            查看账户下的域名与当前 Nameserver，修改前会展示新旧差异并二次确认。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="icon"
            onClick={() => {
              void accountsQuery.refetch()
              void domainsQuery.refetch()
            }}
            disabled={domainsQuery.isFetching}
            title="刷新"
          >
            <RefreshCw className={domainsQuery.isFetching ? "animate-spin" : ""} />
          </Button>
        </div>
      </div>

      {accountsQuery.isLoading ? (
        <Card>
          <CardContent className="p-8">
            <Loader2 className="text-muted-foreground mx-auto size-5 animate-spin" />
          </CardContent>
        </Card>
      ) : accounts.length === 0 ? (
        <Card>
          <CardContent className="text-muted-foreground flex flex-col items-center gap-2 p-10 text-center text-sm">
            <Globe2 className="size-8 opacity-50" />
            <span>尚未配置注册商账户</span>
            <span className="text-xs">先在「注册商」页添加 Porkbun API Key。</span>
          </CardContent>
        </Card>
      ) : (
        <>
          <div className="flex flex-wrap items-center gap-2">
            {accounts.map((a) => (
              <Button
                key={a.id}
                variant={a.id === accountId ? "default" : "outline"}
                size="sm"
                onClick={() => selectAccount(a.id)}
              >
                {a.name}
                {!a.nameserver_management_ready ? (
                  <span title="API Key 缺少 read 或 domains 权限">
                    <AlertTriangle className="ml-1 size-3.5" />
                  </span>
                ) : null}
              </Button>
            ))}
          </div>

          {selectedAccount && !selectedAccount.nameserver_management_ready ? (
            <div className="flex items-start gap-2 rounded-md bg-amber-500/10 px-3 py-2 text-sm text-amber-700 dark:text-amber-400">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" />
              <div>
                该账户的 API Key 缺少 <code className="font-mono">read</code> 或{" "}
                <code className="font-mono">domains</code> 权限，读取域名或提交修改会被 Porkbun
                拒绝。请在 Porkbun 的 API Access 中补充权限后，于「注册商」页重新保存凭据。
              </div>
            </div>
          ) : null}

          <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.15fr)]">
            <Card className="py-0">
              <CardHeader className="flex flex-col gap-3 px-4 pt-4">
                <div className="flex items-center justify-between gap-2">
                  <CardTitle className="text-base">域名</CardTitle>
                  <span className="text-muted-foreground text-xs">
                    {domainsQuery.data
                      ? search.trim()
                        ? `${domains.length} / ${domainsQuery.data.total}`
                        : `${domainsQuery.data.total}`
                      : "—"}
                  </span>
                </div>
                <Input
                  placeholder="搜索域名…"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
              </CardHeader>
              <CardContent className="px-0 pb-0">
                {domainsQuery.isLoading ? (
                  <TableSkeleton rows={6} columns={3} />
                ) : domainsQuery.isError ? (
                  <RegistrarError
                    error={domainsQuery.error}
                    onRetry={() => domainsQuery.refetch()}
                  />
                ) : domains.length === 0 ? (
                  <div className="text-muted-foreground p-8 text-center text-sm">
                    {search ? "没有匹配的域名" : "该账户下没有域名"}
                  </div>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>域名</TableHead>
                        <TableHead>到期</TableHead>
                        <TableHead>API</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {domains.map((d) => (
                        <DomainRow
                          key={d.domain}
                          domain={d}
                          active={d.domain === domainParam}
                          onSelect={() => selectDomain(d.domain)}
                        />
                      ))}
                    </TableBody>
                  </Table>
                )}
              </CardContent>
            </Card>

            {selectedDomain ? (
              <NameserverPanel
                accountId={accountId}
                accountName={selectedAccount?.name}
                domain={selectedDomain}
                onClose={clearDomain}
                onApplied={() => {
                  void domainsQuery.refetch()
                  queryClient.invalidateQueries({
                    queryKey: registrarQueryKeys.nameservers(accountId, selectedDomain.domain),
                  })
                }}
              />
            ) : (
              <Card>
                <CardContent className="text-muted-foreground flex flex-col items-center gap-2 p-10 text-center text-sm">
                  <Server className="size-8 opacity-50" />
                  <span>从左侧选择一个域名</span>
                  <span className="text-xs">选定后可查看并修改它的 Nameserver 委派。</span>
                </CardContent>
              </Card>
            )}
          </div>
        </>
      )}
    </div>
  )
}

function DomainRow({
  domain,
  active,
  onSelect,
}: {
  domain: RegistrarDomain
  active: boolean
  onSelect: () => void
}) {
  return (
    <TableRow
      onClick={onSelect}
      className={cn("cursor-pointer", active && "bg-accent/60")}
    >
      <TableCell className="font-medium">
        <span className="break-all">{domain.domain}</span>
      </TableCell>
      <TableCell className="text-muted-foreground text-sm">
        {domain.expire_date ? formatTime(domain.expire_date) : "-"}
      </TableCell>
      <TableCell>
        {domain.api_access ? (
          <Badge variant="secondary">开启</Badge>
        ) : (
          <Badge variant="outline" title="Porkbun 中未开启该域名的 API Access">
            关闭
          </Badge>
        )}
      </TableCell>
    </TableRow>
  )
}

// RegistrarError renders a failed read with the classified cause and the advice
// for it. The server never returns registrar text, so the mapping lives here.
function RegistrarError({
  error,
  onRetry,
}: {
  error: unknown
  onRetry: () => void
}) {
  const message = error instanceof ApiError ? error.message : "读取失败"
  const kind = classifyClientError(error)
  return (
    <div className="flex flex-col items-center gap-2 p-8 text-center">
      <AlertTriangle className="text-destructive size-6" />
      <span className="text-destructive text-sm">{message}</span>
      {kind ? <span className="text-muted-foreground max-w-sm text-xs">{kind}</span> : null}
      <Button variant="outline" size="sm" onClick={onRetry}>
        重试
      </Button>
    </div>
  )
}

// classifyClientError turns the Connect code into the same vocabulary the apply
// result uses, so a failed read and a failed write explain themselves the same
// way.
function classifyClientError(error: unknown): string | undefined {
  if (!(error instanceof ApiError)) return undefined
  switch (error.status) {
    case 401:
      return failureKindHints.authentication
    case 403:
      return failureKindHints.permission
    case 404:
      return failureKindHints.not_found
    case 429:
      return failureKindHints.rate_limited
    case 503:
      return failureKindHints.network
    default:
      return undefined
  }
}

function NameserverPanel({
  accountId,
  accountName,
  domain,
  onClose,
  onApplied,
}: {
  accountId: string
  accountName?: string
  domain: RegistrarDomain
  onClose: () => void
  onApplied: () => void
}) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState<string[]>(["", ""])
  const [touched, setTouched] = useState(false)
  const [plan, setPlan] = useState<RegistrarNameserverChangePlan | undefined>()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [result, setResult] = useState<RegistrarChangeResult | undefined>()

  const nsQuery = useQuery({
    queryKey: registrarQueryKeys.nameservers(accountId, domain.domain),
    queryFn: () => registrarApi.getNameservers(accountId, domain.domain),
    retry: false,
  })

  // A read resets the editor to the registry's set: the registry is the only
  // authority, so a stale draft must never survive a refresh. The outcome panel is
  // deliberately NOT cleared here — it describes the write that just happened, and
  // the post-write re-read is exactly what triggers this effect.
  useEffect(() => {
    if (!nsQuery.data) return
    const current = nsQuery.data.nameservers
    setDraft(current.length > 0 ? current : ["", ""])
    setTouched(false)
  }, [nsQuery.data])

  // Switching domains starts a new edit, so the previous domain's result must not
  // be shown beside a different domain's nameservers.
  useEffect(() => {
    setResult(undefined)
    setPlan(undefined)
    setConfirmOpen(false)
  }, [domain.domain])

  const errors = useMemo(() => (touched ? validateNameservers(draft) : []), [draft, touched])
  const dirty = nsQuery.data ? !setsEqual(nsQuery.data.nameservers, draft) : false

  const prepareMutation = useMutation({
    mutationFn: () =>
      registrarApi.prepareNameserverChange(accountId, domain.domain, normalizeNameservers(draft)),
    onSuccess: (prepared) => {
      setPlan(prepared)
      setConfirmOpen(true)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "准备变更失败")
    },
  })

  const applyMutation = useMutation({
    mutationFn: (confirmationId: string) => registrarApi.applyNameserverChange(confirmationId),
    onSuccess: async (res) => {
      setResult(res)
      setConfirmOpen(false)
      setPlan(undefined)
      // Re-read regardless of the outcome: a mismatch or a failed readback is
      // exactly the case where the operator needs the real state, not a guess.
      await queryClient.invalidateQueries({
        queryKey: registrarQueryKeys.nameservers(accountId, domain.domain),
      })
      onApplied()
      if (res.outcome === "applied") {
        toast.success("Nameserver 已更新并核对一致")
      } else if (res.outcome === "no_change") {
        toast.info("Nameserver 与目标一致，未提交修改")
      } else {
        toast.warning(outcomeLabels[res.outcome])
      }
    },
    onError: async (err) => {
      // A refused confirmation (expired, already used, prepared by someone else)
      // means the plan is gone. The reviewed diff is stale either way, so the plan
      // is dropped and the current set re-read rather than retried blindly.
      setConfirmOpen(false)
      setPlan(undefined)
      await queryClient.invalidateQueries({
        queryKey: registrarQueryKeys.nameservers(accountId, domain.domain),
      })
      toast.error(err instanceof ApiError ? err.message : "提交失败")
    },
  })

  const cancelMutation = useMutation({
    mutationFn: (confirmationId: string) => registrarApi.cancelNameserverChange(confirmationId),
    onSuccess: () => {
      setPlan(undefined)
      setConfirmOpen(false)
      toast.info("已取消，未写入任何修改")
    },
    onError: () => {
      // Cancelling only voids a local plan. Even if the call fails, nothing was
      // written, so the honest message says so rather than implying a risk.
      setPlan(undefined)
      setConfirmOpen(false)
      toast.info("已关闭确认窗口，未写入任何修改")
    },
  })

  function updateEntry(index: number, value: string) {
    setDraft((prev) => prev.map((ns, i) => (i === index ? value : ns)))
    setTouched(true)
  }

  function addEntry() {
    setDraft((prev) => (prev.length >= MAX_NAMESERVERS ? prev : [...prev, ""]))
    setTouched(true)
  }

  function removeEntry(index: number) {
    setDraft((prev) => prev.filter((_, i) => i !== index))
    setTouched(true)
  }

  const readOnlyReason = !domain.api_access
    ? "该域名在 Porkbun 中未开启 API Access，注册商将拒绝任何修改。请在 Porkbun 控制台开启后再试。"
    : undefined

  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-2 px-4 pt-4">
        <div className="flex min-w-0 flex-col gap-1">
          <CardTitle className="text-base break-all">{domain.domain}</CardTitle>
          <span className="text-muted-foreground text-xs">
            {accountName ? `${accountName} · ` : ""}
            {nsQuery.data?.read_at ? `读取于 ${formatTime(nsQuery.data.read_at)}` : "读取当前 Nameserver"}
          </span>
        </div>
        <div className="flex items-center gap-1">
          <Button
            variant="ghost"
            size="icon"
            onClick={() => nsQuery.refetch()}
            disabled={nsQuery.isFetching}
            title="重新读取"
          >
            <RefreshCw className={cn("size-4", nsQuery.isFetching && "animate-spin")} />
          </Button>
          <Button variant="ghost" size="icon" onClick={onClose} title="关闭">
            <X className="size-4" />
          </Button>
        </div>
      </CardHeader>

      <CardContent className="flex flex-col gap-4 px-4 pb-4">
        {nsQuery.isLoading ? (
          <div className="text-muted-foreground flex items-center gap-2 py-6 text-sm">
            <Loader2 className="size-4 animate-spin" /> 正在读取 Nameserver…
          </div>
        ) : nsQuery.isError ? (
          <RegistrarError error={nsQuery.error} onRetry={() => nsQuery.refetch()} />
        ) : (
          <>
            {nsQuery.data && nsQuery.data.warnings.length > 0 ? (
              <div className="flex flex-col gap-1 rounded-md bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-400">
                {nsQuery.data.warnings.map((warning) => (
                  <span key={warning}>{warning}</span>
                ))}
              </div>
            ) : null}

            {result ? <ResultPanel result={result} onDismiss={() => setResult(undefined)} /> : null}

            <div className="flex flex-col gap-2">
              <Label className="text-xs">Nameserver 列表</Label>
              {draft.map((ns, index) => (
                <div key={index} className="flex items-center gap-2">
                  <span className="text-muted-foreground w-4 shrink-0 text-right text-xs">
                    {index + 1}
                  </span>
                  <Input
                    value={ns}
                    onChange={(e) => updateEntry(index, e.target.value)}
                    placeholder="ns1.example.com"
                    className="font-mono text-sm"
                    spellCheck={false}
                    autoComplete="off"
                  />
                  <Button
                    variant="ghost"
                    size="icon"
                    onClick={() => removeEntry(index)}
                    disabled={draft.length <= MIN_NAMESERVERS}
                    title={draft.length <= MIN_NAMESERVERS ? `至少保留 ${MIN_NAMESERVERS} 项` : "移除"}
                  >
                    <X className="size-4" />
                  </Button>
                </div>
              ))}
              <div className="flex items-center justify-between gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={addEntry}
                  disabled={draft.length >= MAX_NAMESERVERS}
                >
                  <Plus className="size-4" /> 添加一项
                </Button>
                <span className="text-muted-foreground text-xs">
                  {MIN_NAMESERVERS}–{MAX_NAMESERVERS} 项，顺序不影响解析
                </span>
              </div>
            </div>

            {errors.length > 0 ? (
              <div className="flex flex-col gap-1 rounded-md bg-destructive/10 px-3 py-2 text-xs text-destructive">
                {errors.map((error) => (
                  <span key={error}>{error}</span>
                ))}
              </div>
            ) : null}

            {readOnlyReason ? (
              <div className="flex items-start gap-2 rounded-md bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-400">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                {readOnlyReason}
              </div>
            ) : null}

            <div className="flex flex-wrap items-center gap-2">
              <Button
                onClick={() => {
                  setTouched(true)
                  if (validateNameservers(draft).length > 0) return
                  prepareMutation.mutate()
                }}
                disabled={
                  Boolean(readOnlyReason) ||
                  !dirty ||
                  prepareMutation.isPending ||
                  errors.length > 0
                }
              >
                {prepareMutation.isPending ? "准备中…" : "准备变更"}
              </Button>
              <Button
                variant="outline"
                onClick={() => {
                  const current = nsQuery.data?.nameservers ?? []
                  setDraft(current.length > 0 ? current : ["", ""])
                  setTouched(false)
                }}
                disabled={!dirty}
              >
                还原为当前值
              </Button>
              {!dirty && nsQuery.data ? (
                <span className="text-muted-foreground text-xs">与当前一致</span>
              ) : null}
            </div>
          </>
        )}
      </CardContent>

      <RegistrarNameserverConfirmDialog
        open={confirmOpen}
        onOpenChange={(open) => {
          setConfirmOpen(open)
          // Dismissing the dialog is a cancel: the plan must not linger as an
          // applicable approval the operator is no longer looking at.
          if (!open && plan) {
            cancelMutation.mutate(plan.confirmation_id)
          }
        }}
        plan={plan}
        accountName={accountName}
        pending={applyMutation.isPending}
        onConfirm={() => plan && applyMutation.mutate(plan.confirmation_id)}
        onCancel={() => {
          if (plan) cancelMutation.mutate(plan.confirmation_id)
          setConfirmOpen(false)
        }}
      />
    </Card>
  )
}

function ResultPanel({
  result,
  onDismiss,
}: {
  result: RegistrarChangeResult
  onDismiss: () => void
}) {
  const success = outcomeIsSuccess(result.outcome)
  const unknown = outcomeIsUnknown(result.outcome)
  const tone = success ? "success" : unknown ? "warning" : "danger"
  const Icon = success ? CheckCircle2 : unknown ? HelpCircle : AlertTriangle
  const toneClass =
    tone === "success"
      ? "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
      : tone === "warning"
        ? "bg-amber-500/10 text-amber-700 dark:text-amber-400"
        : "bg-destructive/10 text-destructive"

  return (
    <div className={cn("flex flex-col gap-2 rounded-md px-3 py-2 text-sm", toneClass)}>
      <div className="flex items-start justify-between gap-2">
        <span className="flex items-center gap-1.5 font-medium">
          <Icon className="size-4" />
          {outcomeLabels[result.outcome]}
        </span>
        <button onClick={onDismiss} className="opacity-60 hover:opacity-100" title="关闭">
          <X className="size-4" />
        </button>
      </div>
      <span className="text-xs">{outcomeDescriptions[result.outcome]}</span>
      {result.failure_message ? (
        <span className="text-xs">
          {result.failure_kind !== "unspecified" ? `${failureKindLabels[result.failure_kind]}：` : ""}
          {result.failure_message}
        </span>
      ) : null}
      {result.failure_kind !== "unspecified" && failureKindHints[result.failure_kind] ? (
        <span className="text-xs opacity-80">{failureKindHints[result.failure_kind]}</span>
      ) : null}
      {result.readback_nameservers.length > 0 ? (
        <div className="flex flex-col gap-0.5 text-xs">
          <span className="opacity-80">回读结果</span>
          <ol className="font-mono">
            {result.readback_nameservers.map((ns, index) => (
              <li key={ns} className="break-all">
                {index + 1}. {ns}
              </li>
            ))}
          </ol>
        </div>
      ) : null}
      {result.warnings.length > 0 ? (
        <ul className="ml-4 list-disc text-xs">
          {result.warnings.map((warning) => (
            <li key={warning}>{warning}</li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}
