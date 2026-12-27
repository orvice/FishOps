import { useId, useState, type ReactNode } from "react"
import { Link } from "react-router-dom"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { History, RefreshCw } from "lucide-react"

import { ApiError } from "@/lib/api"
import {
  listServerOperations,
  operationHistoryQueryKey,
  type OperationOutcomeValue,
  type OperationSource,
  type OperationTriggerValue,
  type ServerOperation,
} from "@/lib/operation-history-api"
import { formatDuration, formatTime } from "@/lib/format"
import { cn } from "@/lib/utils"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const ALL = "all"

const sourceLabels: Record<OperationSource, string> = {
  ip_rotation: "换 IP",
  ssh: "SSH",
  certificate: "证书",
}

const typeLabels: Record<string, string> = {
  rotate: "更换公网 IP",
  exec: "执行命令",
  exec_async: "后台任务",
  issue: "签发",
  renew: "续期",
  revoke: "吊销",
}

const outcomeLabels: Record<OperationOutcomeValue, string> = {
  in_progress: "进行中",
  succeeded: "成功",
  failed: "失败",
  canceled: "已取消",
  needs_attention: "需人工处理",
  unknown: "结果未知",
}

const outcomeTones: Record<OperationOutcomeValue, string> = {
  in_progress: "bg-sky-500/15 text-sky-700 dark:text-sky-300",
  succeeded: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
  failed: "bg-red-500/15 text-red-700 dark:text-red-300",
  canceled: "bg-muted text-muted-foreground",
  needs_attention: "bg-amber-500/15 text-amber-800 dark:text-amber-300",
  unknown: "bg-muted text-muted-foreground",
}

const triggerLabels: Record<OperationTriggerValue, string> = {
  manual: "手动",
  automatic: "自动",
  approval: "审批后执行",
}

const entrypointLabels: Record<string, string> = {
  api: "控制台",
  mcp: "MCP",
  policy: "自动化策略",
  system: "系统",
}

interface Filters {
  source: OperationSource | typeof ALL
  outcome: OperationOutcomeValue | typeof ALL
  start: string
  end: string
}

const noFilters: Filters = { source: ALL, outcome: ALL, start: "", end: "" }

function toISO(local: string): string | undefined {
  const date = new Date(local)
  return local && !Number.isNaN(date.getTime()) ? date.toISOString() : undefined
}

/**
 * ServerOperationHistoryPanel shows one Server's operations across modules. It is
 * a view only: starting, retrying and resolving stay in the module that owns the
 * operation. The server decides which sources the caller may see.
 */
export function ServerOperationHistoryPanel({ serverId }: { serverId: string }) {
  const [filters, setFilters] = useState<Filters>(noFilters)
  // Tokens of the pages before the current one; the last entry is the current
  // page. A token is only valid for the filters that produced it.
  const [tokens, setTokens] = useState<string[]>([""])

  const query = {
    serverId,
    source: filters.source === ALL ? undefined : filters.source,
    outcome: filters.outcome === ALL ? undefined : filters.outcome,
    startTime: toISO(filters.start),
    endTime: toISO(filters.end),
    pageToken: tokens[tokens.length - 1],
  }
  const { data, isLoading, error, isFetching, refetch } = useQuery({
    queryKey: operationHistoryQueryKey(query),
    queryFn: () => listServerOperations(query),
    // Keeps the table and the source options in place while a filter reloads.
    placeholderData: keepPreviousData,
    refetchInterval: (q) =>
      q.state.data?.operations.some((op) => op.outcome === "in_progress")
        ? 15_000
        : false,
  })
  const operations = data?.operations ?? []
  const nextToken = data?.next_page_token ?? ""
  const sources = data?.available_sources ?? []

  function updateFilters(patch: Partial<Filters>) {
    setFilters((current) => ({ ...current, ...patch }))
    setTokens([""])
  }

  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div>
            <CardTitle className="flex items-center gap-2 text-base">
              <History className="size-4" />
              操作历史
            </CardTitle>
            <CardDescription>
              汇总该服务器的换 IP、SSH 和证书操作，仅供查看。SSH 命令原文不在此显示，请到审计日志查询。
            </CardDescription>
          </div>
          <Button
            variant="outline"
            size="icon"
            onClick={() => refetch()}
            disabled={isFetching}
            aria-label="刷新操作历史"
          >
            <RefreshCw className={isFetching ? "animate-spin" : ""} />
          </Button>
        </div>
      </CardHeader>
      <CardContent className="@container flex flex-col gap-4">
        <div className="grid gap-3 @md:grid-cols-2 @4xl:grid-cols-[1fr_1fr_1fr_1fr_auto]">
          <FilterSelect
            label="类型"
            value={filters.source}
            onChange={(value) =>
              updateFilters({ source: value as Filters["source"] })
            }
            options={sources.map((source) => [source, sourceLabels[source]])}
          />
          <FilterSelect
            label="状态"
            value={filters.outcome}
            onChange={(value) =>
              updateFilters({ outcome: value as Filters["outcome"] })
            }
            options={Object.entries(outcomeLabels)}
          />
          <FilterTime
            label="开始时间"
            value={filters.start}
            onChange={(start) => updateFilters({ start })}
          />
          <FilterTime
            label="结束时间"
            value={filters.end}
            onChange={(end) => updateFilters({ end })}
          />
          <Button
            variant="outline"
            className="self-end"
            onClick={() => updateFilters(noFilters)}
          >
            重置
          </Button>
        </div>

        {isLoading ? (
          <p className="text-muted-foreground py-8 text-center text-sm">加载中…</p>
        ) : error ? (
          <p role="alert" className="text-destructive py-8 text-center text-sm">
            {error instanceof ApiError ? error.message : "加载操作历史失败"}
          </p>
        ) : operations.length === 0 ? (
          <p className="text-muted-foreground py-8 text-center text-sm">
            {nextToken
              ? "这一段没有符合条件的记录，可点「下一页」继续向前查找。"
              : "没有符合条件的操作记录"}
          </p>
        ) : (
          <Table className="block @3xl:table">
            <caption className="sr-only">操作历史，按开始时间从新到旧排列</caption>
            <TableHeader className="hidden @3xl:table-header-group">
              <TableRow>
                <TableHead>操作</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>操作者</TableHead>
                <TableHead>开始时间</TableHead>
                <TableHead>详情</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className="block @3xl:table-row-group">
              {operations.map((op) => (
                <OperationRow key={`${op.source}/${op.operation_id}`} op={op} />
              ))}
            </TableBody>
          </Table>
        )}

        {(tokens.length > 1 || nextToken) && (
          <div className="flex items-center justify-end gap-2">
            <Button
              variant="outline"
              disabled={tokens.length === 1 || isFetching}
              onClick={() => setTokens((stack) => stack.slice(0, -1))}
            >
              上一页
            </Button>
            <Button
              variant="outline"
              disabled={!nextToken || isFetching}
              onClick={() => setTokens((stack) => [...stack, nextToken])}
            >
              下一页
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// Below the container breakpoint each row stacks into a card. The header row is
// hidden there, so every cell brings its own label.
const cellClass =
  "block p-0 whitespace-normal @3xl:table-cell @3xl:p-2 @3xl:align-top"
const labelledCellClass = cn(
  cellClass,
  "before:text-muted-foreground before:mr-2 before:text-xs @3xl:before:content-none"
)

function OperationRow({ op }: { op: ServerOperation }) {
  return (
    <TableRow className="flex flex-col gap-1.5 py-3 @3xl:table-row">
      <TableCell className={cellClass}>
        <div className="flex flex-wrap items-center gap-2">
          <Badge variant="outline">{sourceLabels[op.source]}</Badge>
          <span className="font-medium">{typeLabels[op.type] ?? op.type}</span>
        </div>
        <span className="text-muted-foreground font-mono text-xs break-all">
          {op.operation_id}
        </span>
      </TableCell>
      <TableCell className={cn(labelledCellClass, "before:content-['状态']")}>
        <Badge className={outcomeTones[op.outcome]}>
          {outcomeLabels[op.outcome]}
        </Badge>
        <span className="text-muted-foreground ml-2 text-xs @3xl:mt-1 @3xl:ml-0 @3xl:block">
          {op.raw_status ? `原始状态 ${op.raw_status}` : "未记录原始状态"}
        </span>
      </TableCell>
      <TableCell className={cn(labelledCellClass, "before:content-['操作者']")}>
        <span className="break-words">{op.actor ?? defaultActor(op)}</span>
        <span className="text-muted-foreground ml-2 text-xs @3xl:mt-1 @3xl:ml-0 @3xl:block">
          {origin(op)}
        </span>
      </TableCell>
      <TableCell
        className={cn(
          labelledCellClass,
          "tabular-nums before:content-['开始时间']"
        )}
      >
        {formatTime(op.started_at)}
        <span className="text-muted-foreground ml-2 text-xs @3xl:mt-1 @3xl:ml-0 @3xl:block">
          {elapsed(op)}
        </span>
      </TableCell>
      <TableCell
        className={cn(
          labelledCellClass,
          "flex items-baseline before:shrink-0 before:content-['详情']"
        )}
      >
        <OperationDetail op={op} />
      </TableCell>
    </TableRow>
  )
}

function defaultActor(op: ServerOperation): string {
  return op.entrypoint === "system" ? "系统" : "未记录"
}

function origin(op: ServerOperation): string {
  const parts = [
    op.trigger && triggerLabels[op.trigger],
    op.entrypoint && (entrypointLabels[op.entrypoint] ?? op.entrypoint),
  ].filter(Boolean)
  return parts.length > 0 ? parts.join(" · ") : "未记录触发方式"
}

function elapsed(op: ServerOperation): string {
  if (op.started_at && op.finished_at) {
    const ms = Date.parse(op.finished_at) - Date.parse(op.started_at)
    return `耗时 ${formatDuration(Math.max(0, ms))}`
  }
  return op.outcome === "in_progress" ? "尚未结束" : "未记录结束时间"
}

function OperationDetail({ op }: { op: ServerOperation }) {
  const lines: ReactNode[] = []
  if (op.previous_ip) {
    lines.push(
      <span className="font-mono text-xs">
        {op.previous_ip}
        {op.result_ip && ` → ${op.result_ip}`}
      </span>
    )
  }
  if (op.source === "ssh" && op.outcome !== "in_progress") {
    lines.push(
      op.exit_code === undefined ? "未记录退出码" : `退出码 ${op.exit_code}`
    )
  }
  if (op.managed_certificate_id) {
    lines.push(
      <Link
        className="text-primary underline-offset-4 hover:underline"
        to={`/certificates/managed/${op.managed_certificate_id}`}
      >
        {op.primary_domain ?? "查看证书"}
      </Link>
    )
  }
  if (op.summary) {
    lines.push(<span className="text-muted-foreground">{op.summary}</span>)
  }
  if (op.server_inferred) {
    lines.push(
      <span className="text-muted-foreground text-xs">
        旧记录，按证书当前绑定的服务器推算
      </span>
    )
  }
  if (lines.length === 0) return "-"
  return (
    <div className="flex min-w-0 flex-col gap-1 break-words">
      {lines.map((line, i) => (
        <div key={i}>{line}</div>
      ))}
    </div>
  )
}

function FilterSelect({
  label,
  value,
  onChange,
  options,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  options: [string, string][]
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <Label htmlFor={id} className="text-xs">
        {label}
      </Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value={ALL}>全部{label}</SelectItem>
          {options.map(([key, text]) => (
            <SelectItem key={key} value={key}>
              {text}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

function FilterTime({
  label,
  value,
  onChange,
}: {
  label: string
  value: string
  onChange: (value: string) => void
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <Label htmlFor={id} className="text-xs">
        {label}
      </Label>
      <Input
        id={id}
        type="datetime-local"
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
    </div>
  )
}
