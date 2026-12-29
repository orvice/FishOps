import { useEffect, useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import {
  objectStorageApi,
  objectStorageKeys,
  wasabiRegions,
  type StorageBucket,
  type StorageBucketInput,
} from "@/lib/object-storage-api"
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

function toFormState(bucket?: StorageBucket): StorageBucketInput {
  return {
    name: bucket?.name ?? "",
    region: bucket?.region ?? "",
    bucket: bucket?.bucket ?? "",
    root_prefix: bucket?.root_prefix ?? "",
    access_key_id: bucket?.access_key_id ?? "",
    secret_access_key: "",
  }
}

export function ObjectStorageBucketForm({
  open,
  onOpenChange,
  bucket,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  bucket?: StorageBucket
}) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState(() => toFormState(bucket))

  useEffect(() => {
    if (open) setForm(toFormState(bucket))
  }, [open, bucket])

  const set = (field: keyof StorageBucketInput) => (value: string) =>
    setForm((f) => ({ ...f, [field]: value }))

  const keyChanged = form.access_key_id.trim() !== bucket?.access_key_id
  const regions =
    form.region && !wasabiRegions.some((r) => r.id === form.region)
      ? [...wasabiRegions, { id: form.region, label: "其他" }]
      : wasabiRegions

  const mutation = useMutation({
    mutationFn: () =>
      bucket
        ? objectStorageApi.updateBucket(bucket.id, form)
        : objectStorageApi.createBucket(form),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: objectStorageKeys.all })
      toast.success(bucket ? "Bucket 已更新" : "Bucket 已添加")
      onOpenChange(false)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "保存失败")
    },
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{bucket ? "编辑 Bucket" : "添加 Bucket"}</DialogTitle>
          <DialogDescription>
            保存前会用这组 Key 列一次目录，失败则不保存。FishOps
            只读取，不会修改其中的文件。
          </DialogDescription>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault()
            mutation.mutate()
          }}
        >
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="storage-name">名称</Label>
            <Input
              id="storage-name"
              value={form.name}
              onChange={(e) => set("name")(e.target.value)}
              placeholder="生产日志"
              required
            />
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="storage-region">Wasabi 区域</Label>
              <Select value={form.region} onValueChange={set("region")}>
                <SelectTrigger id="storage-region" className="w-full">
                  <SelectValue placeholder="选择区域" />
                </SelectTrigger>
                <SelectContent>
                  {regions.map((r) => (
                    <SelectItem key={r.id} value={r.id}>
                      {r.id}（{r.label}）
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="storage-bucket">Bucket</Label>
              <Input
                id="storage-bucket"
                value={form.bucket}
                onChange={(e) => set("bucket")(e.target.value)}
                placeholder="my-bucket"
                autoCapitalize="none"
                spellCheck={false}
                required
              />
            </div>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="storage-root">根前缀（可选）</Label>
            <Input
              id="storage-root"
              value={form.root_prefix}
              onChange={(e) => set("root_prefix")(e.target.value)}
              placeholder="app/logs/"
              autoCapitalize="none"
              spellCheck={false}
              aria-describedby="storage-root-hint"
            />
            <p id="storage-root-hint" className="text-muted-foreground text-xs">
              设置后只能浏览这个前缀下的文件。
            </p>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="storage-key-id">Access Key ID</Label>
            <Input
              id="storage-key-id"
              value={form.access_key_id}
              onChange={(e) => set("access_key_id")(e.target.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              required
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="storage-secret">Secret Access Key</Label>
            <Input
              id="storage-secret"
              type="password"
              value={form.secret_access_key}
              onChange={(e) => set("secret_access_key")(e.target.value)}
              placeholder={keyChanged ? "" : "已保存，留空表示不修改"}
              autoComplete="new-password"
              required={keyChanged}
              aria-describedby="storage-secret-hint"
            />
            <p id="storage-secret-hint" className="text-muted-foreground text-xs">
              建议使用只读子用户的 Key，只需该 bucket 的{" "}
              <code>s3:ListBucket</code> 和 <code>s3:GetObject</code> 权限。
            </p>
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
            >
              取消
            </Button>
            <Button type="submit" disabled={mutation.isPending || !form.region}>
              {mutation.isPending ? "校验中…" : "保存"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
