import { useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { HardDrive, Pencil, Plus, Trash2 } from "lucide-react"
import { Link } from "react-router-dom"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import { useAuth } from "@/lib/auth"
import { formatTime } from "@/lib/format"
import {
  objectStorageApi,
  objectStorageKeys,
  type StorageBucket,
} from "@/lib/object-storage-api"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ObjectStorageBucketForm } from "@/components/object-storage-bucket-form"
import { TableSkeleton } from "@/components/table-skeleton"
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

export function ObjectStoragePage() {
  const { user } = useAuth()
  const isAdmin = user?.role === "admin"
  const queryClient = useQueryClient()
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<StorageBucket | undefined>()
  const [deleting, setDeleting] = useState<StorageBucket | undefined>()

  const bucketsQuery = useQuery({
    queryKey: objectStorageKeys.buckets,
    queryFn: objectStorageApi.listBuckets,
    enabled: isAdmin,
    retry: false,
  })
  const buckets = bucketsQuery.data ?? []

  const deleteMutation = useMutation({
    mutationFn: (id: string) => objectStorageApi.deleteBucket(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: objectStorageKeys.buckets })
      toast.success("Bucket 配置已删除")
      setDeleting(undefined)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "删除失败")
    },
  })

  const openForm = (bucket?: StorageBucket) => {
    setEditing(bucket)
    setFormOpen(true)
  }

  return (
    <div className="animate-enter flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold">对象存储</h1>
          <p className="text-muted-foreground text-sm">
            浏览 Wasabi bucket 中的文件，只读。
          </p>
        </div>
        {isAdmin ? (
          <Button onClick={() => openForm()}>
            <Plus />
            添加 Bucket
          </Button>
        ) : null}
      </div>

      <Card className="py-0">
        <CardContent className="px-0">
          {!isAdmin ? (
            <p className="text-muted-foreground p-10 text-center text-sm">
              该功能仅限管理员使用。
            </p>
          ) : bucketsQuery.isLoading ? (
            <TableSkeleton rows={3} columns={5} />
          ) : bucketsQuery.isError ? (
            <p role="alert" className="text-destructive p-8 text-center text-sm">
              {bucketsQuery.error instanceof ApiError
                ? bucketsQuery.error.message
                : "加载失败"}
            </p>
          ) : buckets.length === 0 ? (
            <div className="text-muted-foreground flex flex-col items-center gap-2 p-10 text-center text-sm">
              <HardDrive className="size-8 opacity-50" />
              还没有 bucket，添加后即可浏览其中的文件。
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>名称</TableHead>
                  <TableHead>Bucket</TableHead>
                  <TableHead className="hidden sm:table-cell">区域</TableHead>
                  <TableHead className="hidden md:table-cell">
                    Access Key ID
                  </TableHead>
                  <TableHead className="hidden lg:table-cell">最近校验</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {buckets.map((b) => (
                  <TableRow key={b.id}>
                    <TableCell className="font-medium">
                      <Link
                        to={`/object-storage/${encodeURIComponent(b.id)}`}
                        className="hover:underline"
                      >
                        {b.name}
                      </Link>
                    </TableCell>
                    <TableCell className="font-mono text-xs break-all whitespace-normal">
                      {b.bucket}
                      {b.root_prefix ? `/${b.root_prefix}` : ""}
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden sm:table-cell">
                      {b.region}
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden font-mono text-xs md:table-cell">
                      {b.access_key_id}
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden lg:table-cell">
                      {formatTime(b.credentials_verified_at)}
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => openForm(b)}
                          title="编辑或轮换 Key"
                          aria-label={`编辑 ${b.name}`}
                        >
                          <Pencil />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => setDeleting(b)}
                          title="删除"
                          aria-label={`删除 ${b.name}`}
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

      <ObjectStorageBucketForm
        open={formOpen}
        onOpenChange={setFormOpen}
        bucket={editing}
      />
      <ConfirmDialog
        open={Boolean(deleting)}
        onOpenChange={(open) => !open && setDeleting(undefined)}
        title="删除 Bucket 配置"
        description={`确定要删除「${deleting?.name}」吗？只会移除 FishOps 中的配置和 Key，Wasabi 上的文件不受影响。`}
        pending={deleteMutation.isPending}
        onConfirm={() => deleting && deleteMutation.mutate(deleting.id)}
      />
    </div>
  )
}
