import { useState, type ReactNode } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Download } from "lucide-react"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import { formatBytes, formatTime } from "@/lib/format"
import {
  objectStorageApi,
  objectStorageKeys,
  type StorageObjectDetails,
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
import { Skeleton } from "@/components/ui/skeleton"

// Every read is audited, so nothing is fetched again just because the window got
// focus.
const readOnce = {
  retry: false,
  staleTime: Infinity,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
} as const

function errorText(err: unknown): string {
  return err instanceof ApiError ? err.message : "加载失败"
}

export function ObjectStorageObjectDialog({
  bucketId,
  objectKey,
  onClose,
}: {
  bucketId: string
  /** Undefined closes the dialog. */
  objectKey?: string
  onClose: () => void
}) {
  return (
    <Dialog open={objectKey !== undefined} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
        {objectKey !== undefined ? (
          <ObjectDetails key={objectKey} bucketId={bucketId} objectKey={objectKey} />
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

function ObjectDetails({
  bucketId,
  objectKey,
}: {
  bucketId: string
  objectKey: string
}) {
  const detailsQuery = useQuery({
    ...readOnce,
    queryKey: objectStorageKeys.object(bucketId, objectKey),
    queryFn: () => objectStorageApi.getObject(bucketId, objectKey),
    // The object may have been replaced since it was last opened.
    gcTime: 0,
  })
  const details = detailsQuery.data

  const download = useMutation({
    mutationFn: () => objectStorageApi.presign(bucketId, objectKey, "download"),
    onSuccess: (url) => {
      const link = document.createElement("a")
      link.href = url
      link.rel = "noreferrer"
      link.click()
    },
    onError: (err) => toast.error(errorText(err)),
  })

  return (
    <>
      <DialogHeader className="min-w-0">
        <DialogTitle className="pr-6 break-all">
          {objectKey.split("/").pop() || objectKey}
        </DialogTitle>
        <DialogDescription className="font-mono text-xs break-all">
          {objectKey}
        </DialogDescription>
      </DialogHeader>

      {detailsQuery.isPending ? (
        <Skeleton className="h-48 w-full" />
      ) : detailsQuery.isError ? (
        <p role="alert" className="text-destructive text-sm">
          {errorText(detailsQuery.error)}
        </p>
      ) : details ? (
        <div className="flex min-w-0 flex-col gap-4">
          <Properties details={details} />
          {details.preview === "image" ? (
            <ImagePreview bucketId={bucketId} objectKey={objectKey} />
          ) : (
            <TextPreview
              bucketId={bucketId}
              objectKey={objectKey}
              automatic={details.preview === "text"}
            />
          )}
        </div>
      ) : null}

      <DialogFooter>
        <Button
          onClick={() => download.mutate()}
          disabled={!details || download.isPending}
        >
          <Download />
          下载
        </Button>
      </DialogFooter>
    </>
  )
}

function Properties({ details }: { details: StorageObjectDetails }) {
  const { object } = details
  const rows: [string, ReactNode][] = [
    ["大小", `${formatBytes(object.size)}（${object.size.toLocaleString("zh-CN")} 字节）`],
    ["类型", details.content_type || "-"],
    ["修改时间", formatTime(object.last_modified)],
    ["ETag", object.etag || "-"],
  ]
  if (details.content_encoding) rows.push(["编码", details.content_encoding])
  if (details.cache_control) rows.push(["缓存", details.cache_control])
  for (const [name, value] of Object.entries(details.metadata)) {
    rows.push([`x-amz-meta-${name}`, value])
  }
  return (
    <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1.5 text-sm">
      {rows.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-muted-foreground">{label}</dt>
          <dd className="break-all">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function ImagePreview({
  bucketId,
  objectKey,
}: {
  bucketId: string
  objectKey: string
}) {
  const [failed, setFailed] = useState(false)
  const urlQuery = useQuery({
    ...readOnce,
    queryKey: objectStorageKeys.image(bucketId, objectKey),
    queryFn: () => objectStorageApi.presign(bucketId, objectKey, "image"),
    // The URL expires after five minutes, so it is not kept once the dialog closes.
    gcTime: 0,
  })
  if (urlQuery.isError || failed) {
    return (
      <p role="alert" className="text-destructive text-sm">
        {failed ? "图片无法显示，可下载后查看。" : errorText(urlQuery.error)}
      </p>
    )
  }
  if (!urlQuery.data) return <Skeleton className="h-64 w-full" />
  return (
    <img
      src={urlQuery.data}
      alt={objectKey.split("/").pop()}
      // The console address must not reach the storage provider.
      referrerPolicy="no-referrer"
      onError={() => setFailed(true)}
      className="bg-muted max-h-[55vh] max-w-full self-center rounded-md object-contain"
    />
  )
}

function TextPreview({
  bucketId,
  objectKey,
  automatic,
}: {
  bucketId: string
  objectKey: string
  /** Load at once. Otherwise the type is unknown and the operator decides. */
  automatic: boolean
}) {
  const [requested, setRequested] = useState(automatic)
  const textQuery = useQuery({
    ...readOnce,
    queryKey: objectStorageKeys.text(bucketId, objectKey),
    queryFn: () => objectStorageApi.previewText(bucketId, objectKey),
    enabled: requested,
    gcTime: 0,
  })

  if (!requested) {
    return (
      <div className="text-muted-foreground flex flex-wrap items-center gap-3 text-sm">
        这种文件没有预览。
        <Button variant="outline" size="sm" onClick={() => setRequested(true)}>
          按文本查看
        </Button>
      </div>
    )
  }
  if (textQuery.isPending) return <Skeleton className="h-64 w-full" />
  if (textQuery.isError) {
    return (
      <p role="alert" className="text-destructive text-sm">
        {errorText(textQuery.error)}
      </p>
    )
  }
  const { text, truncated, binary } = textQuery.data
  if (binary) {
    return (
      <p className="text-muted-foreground text-sm">内容不是文本，可下载后查看。</p>
    )
  }
  if (text === "") {
    return <p className="text-muted-foreground text-sm">文件是空的。</p>
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {truncated ? (
        <p className="text-muted-foreground text-xs">
          只显示前 256 KB，完整内容请下载。
        </p>
      ) : null}
      <pre
        tabIndex={0}
        role="region"
        aria-label="文件内容"
        className="bg-muted max-h-[50vh] overflow-auto rounded-md p-3 font-mono text-xs"
      >
        {text}
      </pre>
    </div>
  )
}
