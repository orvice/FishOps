import { useState } from "react"
import { Link } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, ListChecks, Pencil, Plus, Trash2 } from "lucide-react"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import { useAuth } from "@/lib/auth"
import {
  jobTemplateApi,
  jobTemplatesQueryKey,
  type JobTemplate,
} from "@/lib/kubernetes-job-api"
import { kubernetesPaths } from "@/lib/kubernetes-ui"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { KubernetesJobTemplateForm } from "@/components/kubernetes-job-template-form"
import { TableSkeleton } from "@/components/table-skeleton"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

export function KubernetesJobTemplatesPage() {
  const { user } = useAuth()
  const isAdmin = user?.role === "admin"
  const queryClient = useQueryClient()
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<JobTemplate | undefined>()
  const [deleting, setDeleting] = useState<JobTemplate | undefined>()

  const query = useQuery({
    queryKey: jobTemplatesQueryKey,
    queryFn: jobTemplateApi.list,
    enabled: isAdmin,
    retry: false,
  })
  const templates = query.data ?? []

  const deleteMutation = useMutation({
    mutationFn: (id: string) => jobTemplateApi.remove(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: jobTemplatesQueryKey })
      toast.success("Job 模板已删除")
      setDeleting(undefined)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "删除失败")
    },
  })

  const openForm = (template?: JobTemplate) => {
    setEditing(template)
    setFormOpen(true)
  }

  return (
    <div className="animate-enter flex flex-col gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h1 className="text-2xl font-semibold">Job 模板</h1>
          <p className="text-muted-foreground text-sm">
            批准可以通过 MCP 运行的一次性 Job。模板启用后，还要在{" "}
            <Link to="/mcp" className="text-primary hover:underline">
              MCP Token
            </Link>{" "}
            上逐个授予才能运行。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button asChild variant="outline" size="sm">
            <Link to={kubernetesPaths.clusters}>
              <ArrowLeft />
              管理集群
            </Link>
          </Button>
          {isAdmin ? (
            <Button size="sm" onClick={() => openForm()}>
              <Plus />
              新建模板
            </Button>
          ) : null}
        </div>
      </div>

      <Card className="py-0">
        <CardContent className="px-0">
          {!isAdmin ? (
            <p className="text-muted-foreground p-10 text-center text-sm">
              该功能仅限管理员使用。
            </p>
          ) : query.isLoading ? (
            <TableSkeleton rows={3} columns={5} />
          ) : query.isError ? (
            <p role="alert" className="text-destructive p-8 text-center text-sm">
              {query.error instanceof ApiError ? query.error.message : "加载失败"}
            </p>
          ) : templates.length === 0 ? (
            <div className="text-muted-foreground flex flex-col items-center gap-2 p-10 text-center text-sm">
              <ListChecks className="size-8 opacity-50" />
              还没有 Job 模板。
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>名称</TableHead>
                  <TableHead>集群 / 命名空间</TableHead>
                  <TableHead className="hidden md:table-cell">镜像与命令</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {templates.map((template) => (
                  <TableRow key={template.id}>
                    <TableCell className="whitespace-normal">
                      <div className="font-medium">{template.name}</div>
                      {template.description ? (
                        <div className="text-muted-foreground text-xs">
                          {template.description}
                        </div>
                      ) : null}
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      {template.cluster_id} / {template.namespace}
                    </TableCell>
                    <TableCell className="hidden max-w-md font-mono text-xs break-all whitespace-normal md:table-cell">
                      <div>{template.image}</div>
                      <div className="text-muted-foreground">
                        {[...template.command, ...template.args].join(" ")}
                      </div>
                    </TableCell>
                    <TableCell>
                      <Badge variant={template.enabled ? "secondary" : "outline"}>
                        {template.enabled ? "已启用" : "已停用"}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => openForm(template)}
                          title="编辑"
                          aria-label={`编辑 ${template.name}`}
                        >
                          <Pencil />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => setDeleting(template)}
                          title="删除"
                          aria-label={`删除 ${template.name}`}
                        >
                          <Trash2 className="text-destructive" />
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <KubernetesJobTemplateForm
        open={formOpen}
        onOpenChange={setFormOpen}
        template={editing}
      />
      <ConfirmDialog
        open={Boolean(deleting)}
        onOpenChange={(open) => !open && setDeleting(undefined)}
        title="删除 Job 模板"
        description={`确定要删除「${deleting?.name}」吗？已授权的 Token 将不能再运行它；已经创建的 Job 不受影响。`}
        pending={deleteMutation.isPending}
        onConfirm={() => deleting && deleteMutation.mutate(deleting.id)}
      />
    </div>
  )
}
