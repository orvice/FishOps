import { useId, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Link } from "react-router-dom"
import { LoaderCircle } from "lucide-react"

import { listClusters, kubernetesQueryKeys } from "@/lib/kubernetes-api"
import { jobTemplateApi, jobTemplatesQueryKey } from "@/lib/kubernetes-job-api"
import { kubernetesPaths } from "@/lib/kubernetes-ui"
import type { KubernetesPermissionValue, KubernetesTokenAccess } from "@/lib/types"
import { Badge } from "@/components/ui/badge"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

// The permission levels, with the effect each has stated in the label rather
// than left to the reader. "none" is the default and is not a bug: a token that
// was never explicitly authorized must not reach a cluster.
const permissionOptions: Array<{
  value: KubernetesPermissionValue
  label: string
  hint: string
}> = [
  {
    value: "none",
    label: "无权限（none）",
    hint: "默认。不能调用任何 Kubernetes 工具。",
  },
  {
    value: "read",
    label: "只读（read）",
    hint: "可列出/读取资源、Events 与容器日志。",
  },
  {
    value: "write",
    label: "读写（write）",
    hint: "在只读之上增加改镜像、扩缩容、滚动重启与 Ingress 路由替换。",
  },
  {
    value: "exec",
    label: "读写 + 执行命令（exec）",
    hint: "在读写之上增加在容器内执行任意命令。命令可以读到容器的环境变量和挂载的 Secret，只授予确实需要的 Token。",
  },
]

export const emptyTokenAccess: KubernetesTokenAccess = {
  permission: "none",
  clusters: [],
  jobTemplates: [],
}

// tokenAccessError returns why a grant cannot be saved. The server checks the same
// rule: a permission without a cluster reaches nothing.
export function tokenAccessError(
  access: KubernetesTokenAccess
): string | undefined {
  if (access.permission !== "none" && access.clusters.length === 0) {
    return "请至少选择一个集群"
  }
  return undefined
}

// KubernetesTokenAccessEditor edits a token's whole grant, because the server
// replaces it as a whole.
export function KubernetesTokenAccessEditor({
  value,
  onChange,
  error,
  disabled,
}: {
  value: KubernetesTokenAccess
  onChange: (value: KubernetesTokenAccess) => void
  error?: string
  disabled?: boolean
}) {
  const id = useId()
  const granted = value.permission !== "none"
  // The cluster list is the same redacted ListClusters response the browser uses,
  // so the picker can only offer clusters that actually exist and are enabled.
  const clustersQuery = useQuery({
    queryKey: kubernetesQueryKeys.clusters,
    queryFn: listClusters,
    staleTime: 60_000,
    // On failure the picker falls back to typed ids: refusing to configure a token
    // is worse than letting an operator type an id the deployment configures.
    retry: false,
  })
  const templatesQuery = useQuery({
    queryKey: jobTemplatesQueryKey,
    queryFn: jobTemplateApi.list,
    enabled: granted,
    retry: false,
  })

  const clusters = clustersQuery.data ?? []
  const templates = templatesQuery.data ?? []
  const reaches = (clusterId: string, allowed = value.clusters) =>
    allowed.includes("*") || allowed.includes(clusterId)
  const offeredTemplates = templates.filter((t) => reaches(t.cluster_id))

  // A cluster or template that was deleted or disabled is still in the grant. It is
  // listed so that it can be seen and removed.
  const staleClusters = value.clusters.filter(
    (entry) => entry !== "*" && !clusters.some((c) => c.id === entry)
  )
  const staleTemplates = value.jobTemplates.filter(
    (entry) => !offeredTemplates.some((t) => t.id === entry)
  )

  function setClusters(next: string[]) {
    onChange({
      ...value,
      clusters: next,
      // A template goes with its cluster: the server refuses one the token could not
      // reach.
      jobTemplates: value.jobTemplates.filter((entry) => {
        const template = templates.find((t) => t.id === entry)
        return !template || reaches(template.cluster_id, next)
      }),
    })
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-permission`}>Kubernetes 权限</Label>
        <Select
          value={value.permission}
          onValueChange={(next) =>
            onChange(
              next === "none"
                ? emptyTokenAccess
                : { ...value, permission: next as KubernetesPermissionValue }
            )
          }
          disabled={disabled}
        >
          <SelectTrigger
            id={`${id}-permission`}
            className="w-full"
            aria-describedby={`${id}-permission-hint`}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {permissionOptions.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <p id={`${id}-permission-hint`} className="text-muted-foreground text-xs">
          {permissionOptions.find((option) => option.value === value.permission)?.hint}
        </p>
      </div>

      {granted ? (
        <fieldset
          className="flex flex-col gap-2"
          disabled={disabled}
          aria-describedby={`${id}-clusters-hint`}
        >
          <legend className="mb-2 text-sm font-medium">可访问的集群</legend>
          {clustersQuery.isLoading ? (
            <Loading label="加载集群列表…" />
          ) : clustersQuery.isError ? (
            <ClusterIDInput
              initial={value.clusters}
              // Templates are left alone here: an id that is only half typed would
              // otherwise drop the templates of the cluster it is going to name.
              onChange={(next) => onChange({ ...value, clusters: next })}
            />
          ) : (
            <>
              {value.clusters.includes("*") ? (
                <Option
                  label="全部集群"
                  detail="*"
                  checked
                  onToggle={() => setClusters(toggled(value.clusters, "*"))}
                />
              ) : null}
              {clusters.map((cluster) => (
                <Option
                  key={cluster.id}
                  label={cluster.name}
                  detail={cluster.id}
                  checked={value.clusters.includes(cluster.id)}
                  onToggle={() => setClusters(toggled(value.clusters, cluster.id))}
                />
              ))}
              {staleClusters.map((entry) => (
                <Option
                  key={entry}
                  label={entry}
                  detail="已删除或停用"
                  checked
                  onToggle={() => setClusters(toggled(value.clusters, entry))}
                />
              ))}
            </>
          )}
          <p id={`${id}-clusters-hint`} className="text-muted-foreground text-xs">
            {clustersQuery.isError
              ? "无法列出集群，请直接填写集群 ID，多个用逗号分隔。"
              : clustersQuery.isSuccess && clusters.length === 0
                ? "还没有可授予的集群。"
                : "Token 只能访问勾选的集群。"}
            {clustersQuery.isSuccess && clusters.length === 0 ? (
              <Link
                to={kubernetesPaths.clusters}
                className="text-primary ml-1 hover:underline"
              >
                添加集群
              </Link>
            ) : null}
          </p>
          {error ? (
            <p role="alert" className="text-destructive text-xs">
              {error}
            </p>
          ) : null}
        </fieldset>
      ) : null}

      {granted ? (
        <fieldset
          className="flex flex-col gap-2"
          disabled={disabled}
          aria-describedby={`${id}-templates-hint`}
        >
          <legend className="mb-2 text-sm font-medium">可运行的 Job 模板</legend>
          {templatesQuery.isLoading ? (
            <Loading label="加载 Job 模板…" />
          ) : (
            <>
              {offeredTemplates.map((template) => (
                <Option
                  key={template.id}
                  label={template.name}
                  detail={`${template.cluster_id} / ${template.namespace}${template.enabled ? "" : "（已停用）"}`}
                  checked={value.jobTemplates.includes(template.id)}
                  onToggle={() =>
                    onChange({
                      ...value,
                      jobTemplates: toggled(value.jobTemplates, template.id),
                    })
                  }
                />
              ))}
              {staleTemplates.map((entry) => (
                <Option
                  key={entry}
                  label={templates.find((t) => t.id === entry)?.name ?? entry}
                  detail={
                    templatesQuery.isError
                      ? "无法加载详情"
                      : templates.some((t) => t.id === entry)
                        ? "所在集群未授权"
                        : "已删除，请取消勾选"
                  }
                  checked
                  onToggle={() =>
                    onChange({
                      ...value,
                      jobTemplates: toggled(value.jobTemplates, entry),
                    })
                  }
                />
              ))}
            </>
          )}
          {templatesQuery.isError ? (
            <p role="alert" className="text-destructive text-xs">
              无法加载 Job 模板，暂时不能授予新模板。
              {staleTemplates.length > 0
                ? "取消某个集群的授权时，请把它的模板一起取消勾选，否则无法保存。"
                : ""}
            </p>
          ) : null}
          <p id={`${id}-templates-hint`} className="text-muted-foreground text-xs">
            {templatesQuery.isSuccess && offeredTemplates.length === 0
              ? "所选集群还没有 Job 模板。"
              : "需要逐个授予，任何权限级别都不包含运行 Job。"}
            <Link
              to={kubernetesPaths.jobTemplates}
              className="text-primary ml-1 hover:underline"
            >
              管理 Job 模板
            </Link>
          </p>
        </fieldset>
      ) : null}
    </div>
  )
}

function toggled(values: string[], value: string): string[] {
  return values.includes(value)
    ? values.filter((entry) => entry !== value)
    : [...values, value]
}

// ClusterIDInput takes cluster ids as text. It keeps what was typed: rebuilding the
// text from the parsed ids would delete a comma as soon as it was entered.
function ClusterIDInput({
  initial,
  onChange,
}: {
  initial: string[]
  onChange: (clusters: string[]) => void
}) {
  const [text, setText] = useState(initial.join(","))
  return (
    <Input
      className="font-mono"
      aria-label="集群 ID，多个用逗号分隔"
      value={text}
      onChange={(event) => {
        setText(event.target.value)
        onChange(
          event.target.value
            .split(",")
            .map((entry) => entry.trim())
            .filter(Boolean)
        )
      }}
      placeholder="air,tiger"
      autoCapitalize="none"
      autoCorrect="off"
      spellCheck={false}
    />
  )
}

function Loading({ label }: { label: string }) {
  return (
    <div className="text-muted-foreground flex items-center gap-2 text-sm">
      <LoaderCircle className="size-4 animate-spin" />
      {label}
    </div>
  )
}

function Option({
  label,
  detail,
  checked,
  onToggle,
}: {
  label: string
  detail: string
  checked: boolean
  onToggle: () => void
}) {
  return (
    <label className="flex min-h-6 items-center gap-2 text-sm">
      <input
        type="checkbox"
        className="accent-primary size-4 shrink-0"
        checked={checked}
        onChange={onToggle}
      />
      <span className="min-w-0 break-all">{label}</span>
      <span className="text-muted-foreground font-mono text-xs break-all">
        {detail}
      </span>
    </label>
  )
}

// KubernetesTokenAccessBadges renders a token's Kubernetes grant for the list.
// "none" is shown plainly rather than as an error: it is the safe default, and
// making it look broken would push operators to grant access they do not need.
export function KubernetesTokenAccessBadges({
  permission,
  clusters,
  jobTemplateCount,
}: {
  permission: KubernetesPermissionValue
  clusters: string[]
  jobTemplateCount: number
}) {
  if (permission === "none") {
    return <Badge variant="outline">无 K8s 权限</Badge>
  }
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      <Badge
        variant="outline"
        className={
          permission === "exec"
            ? "bg-red-500/10 text-red-700 dark:text-red-400"
            : permission === "write"
              ? "bg-amber-500/10 text-amber-700 dark:text-amber-400"
              : "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
        }
      >
        {permission === "exec"
          ? "读写 + 执行命令"
          : permission === "write"
            ? "读写"
            : "只读"}
      </Badge>
      {clusters.length === 0 ? (
        <span className="text-muted-foreground text-xs">无集群</span>
      ) : (
        clusters.map((cluster) => (
          <code key={cluster} className="bg-muted rounded px-1.5 py-0.5 text-xs">
            {cluster}
          </code>
        ))
      )}
      {jobTemplateCount > 0 ? (
        <Badge variant="outline">{jobTemplateCount} 个 Job 模板</Badge>
      ) : null}
    </div>
  )
}
