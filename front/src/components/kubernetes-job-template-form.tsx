import { useEffect, useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import {
  kubernetesQueryKeys,
  listKubernetesClusterConfigs,
} from "@/lib/kubernetes-api"
import {
  jobTemplateApi,
  jobTemplatesQueryKey,
  type JobTemplate,
} from "@/lib/kubernetes-job-api"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

// Arguments are edited one per line, so an argument may contain spaces without any
// quoting rules to learn.
const toLines = (values?: string[]) => (values ?? []).join("\n")
const fromLines = (text: string) =>
  text === "" ? [] : text.replace(/\n$/, "").split("\n")

function toFormState(template?: JobTemplate) {
  return {
    name: template?.name ?? "",
    description: template?.description ?? "",
    cluster_id: template?.cluster_id ?? "",
    namespace: template?.namespace ?? "",
    image: template?.image ?? "",
    command: toLines(template?.command),
    args: toLines(template?.args),
    service_account_name: template?.service_account_name ?? "",
    timeout_seconds: String(template?.timeout_seconds ?? 600),
    // A new template starts disabled, so saving it and approving it are two steps.
    enabled: template?.enabled ?? false,
  }
}

type FormState = ReturnType<typeof toFormState>

const textareaClass =
  "border-input focus-visible:border-ring focus-visible:ring-ring/50 field-sizing-content max-h-60 min-h-16 w-full rounded-md border bg-transparent p-3 font-mono text-xs shadow-xs outline-none focus-visible:ring-[3px]"

// Identifiers and commands must reach the cluster exactly as typed.
const verbatim = {
  autoCapitalize: "none",
  autoComplete: "off",
  autoCorrect: "off",
  spellCheck: false,
} as const

export function KubernetesJobTemplateForm({
  open,
  onOpenChange,
  template,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  template?: JobTemplate
}) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState(() => toFormState(template))
  const [clusterError, setClusterError] = useState(false)

  useEffect(() => {
    if (open) {
      setForm(toFormState(template))
      setClusterError(false)
    }
  }, [open, template])

  const set = <K extends keyof FormState>(field: K, value: FormState[K]) =>
    setForm((current) => ({ ...current, [field]: value }))

  const clustersQuery = useQuery({
    queryKey: kubernetesQueryKeys.clusterConfigs,
    queryFn: listKubernetesClusterConfigs,
    enabled: open,
  })

  const mutation = useMutation({
    mutationFn: () => {
      const input = {
        ...form,
        command: fromLines(form.command),
        args: fromLines(form.args),
        timeout_seconds: Number(form.timeout_seconds),
      }
      return template
        ? jobTemplateApi.update(template.id, input)
        : jobTemplateApi.create(input)
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: jobTemplatesQueryKey })
      toast.success(template ? "Job 模板已更新" : "Job 模板已创建")
      onOpenChange(false)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "保存失败")
    },
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{template ? "编辑 Job 模板" : "新建 Job 模板"}</DialogTitle>
          <DialogDescription>
            调用方只能选择模板，不能改动其中任何内容。失败后不会自动重试。
          </DialogDescription>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!form.cluster_id) {
              setClusterError(true)
              document.getElementById("job-cluster")?.focus()
              return
            }
            mutation.mutate()
          }}
        >
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="job-name">名称</Label>
            <Input
              id="job-name"
              value={form.name}
              onChange={(e) => set("name", e.target.value)}
              placeholder="数据库迁移"
              required
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="job-description">说明（可选）</Label>
            <Input
              id="job-description"
              value={form.description}
              onChange={(e) => set("description", e.target.value)}
              placeholder="什么时候运行，运行前要确认什么"
            />
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="job-cluster">集群</Label>
              <Select
                value={form.cluster_id}
                onValueChange={(value) => {
                  set("cluster_id", value)
                  setClusterError(false)
                }}
                disabled={Boolean(template)}
              >
                <SelectTrigger
                  id="job-cluster"
                  className="w-full"
                  aria-invalid={clusterError}
                  aria-describedby="job-target-hint"
                >
                  <SelectValue placeholder="选择集群" />
                </SelectTrigger>
                <SelectContent>
                  {/* A template can outlive its cluster; keep showing which it was. */}
                  {template &&
                  !clustersQuery.data?.some((c) => c.id === template.cluster_id) ? (
                    <SelectItem value={template.cluster_id}>
                      {template.cluster_id}
                    </SelectItem>
                  ) : null}
                  {(clustersQuery.data ?? []).map((cluster) => (
                    <SelectItem key={cluster.id} value={cluster.id}>
                      {cluster.name}（{cluster.id}）
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {clusterError ? (
                <p role="alert" className="text-destructive text-xs">
                  请选择集群
                </p>
              ) : null}
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="job-namespace">命名空间</Label>
              <Input
                id="job-namespace"
                value={form.namespace}
                onChange={(e) => set("namespace", e.target.value)}
                disabled={Boolean(template)}
                aria-describedby="job-target-hint"
                required
                {...verbatim}
              />
            </div>
            <p
              id="job-target-hint"
              className="text-muted-foreground -mt-2 text-xs sm:col-span-2"
            >
              {template
                ? "集群和命名空间创建后不能修改，需要时请新建模板。"
                : "创建后不能修改。"}
            </p>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="job-image">镜像</Label>
            <Input
              id="job-image"
              className="font-mono"
              value={form.image}
              onChange={(e) => set("image", e.target.value)}
              placeholder="ghcr.io/org/app:v1.2.3"
              aria-describedby="job-image-hint"
              required
              {...verbatim}
            />
            <p id="job-image-hint" className="text-muted-foreground text-xs">
              建议用摘要或不会变动的标签，否则批准之后镜像内容仍可能改变。
            </p>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="job-command">命令</Label>
            <textarea
              id="job-command"
              className={textareaClass}
              value={form.command}
              onChange={(e) => set("command", e.target.value)}
              placeholder={"bin/rails\ndb:migrate"}
              aria-describedby="job-command-hint"
              required
              {...verbatim}
            />
            <p id="job-command-hint" className="text-muted-foreground text-xs">
              每行一个参数，第一行是可执行文件。不经过 shell，也不使用镜像自带的 entrypoint。
            </p>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="job-args">参数（可选）</Label>
            <textarea
              id="job-args"
              className={textareaClass}
              value={form.args}
              onChange={(e) => set("args", e.target.value)}
              aria-describedby="job-args-hint"
              {...verbatim}
            />
            <p id="job-args-hint" className="text-muted-foreground text-xs">
              每行一个，接在命令之后。命令和参数会写入审计日志，不要包含密钥。
            </p>
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="job-service-account">ServiceAccount（可选）</Label>
              <Input
                id="job-service-account"
                value={form.service_account_name}
                onChange={(e) => set("service_account_name", e.target.value)}
                aria-describedby="job-service-account-hint"
                {...verbatim}
              />
              <p
                id="job-service-account-hint"
                className="text-muted-foreground text-xs"
              >
                留空时 Job 拿不到集群 API 凭据。
              </p>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="job-timeout">超时（秒）</Label>
              <Input
                id="job-timeout"
                type="number"
                min={1}
                max={21600}
                value={form.timeout_seconds}
                onChange={(e) => set("timeout_seconds", e.target.value)}
                aria-describedby="job-timeout-hint"
                required
              />
              <p id="job-timeout-hint" className="text-muted-foreground text-xs">
                到时会终止 Job，最长 21600 秒（6 小时）。
              </p>
            </div>
          </div>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              className="accent-primary size-4"
              checked={form.enabled}
              onChange={(e) => set("enabled", e.target.checked)}
            />
            启用，允许已授权的 Token 运行
          </label>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
            >
              取消
            </Button>
            <Button type="submit" disabled={mutation.isPending}>
              {mutation.isPending ? "保存中…" : "保存模板"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
