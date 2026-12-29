import { useEffect, useState } from "react"
import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { File, Folder, RefreshCw, Search } from "lucide-react"
import { Link, useParams, useSearchParams } from "react-router-dom"

import { ApiError } from "@/lib/api"
import { useAuth } from "@/lib/auth"
import { formatBytes, formatTime } from "@/lib/format"
import { objectStorageApi, objectStorageKeys } from "@/lib/object-storage-api"
import { ObjectStorageObjectDialog } from "@/components/object-storage-object-dialog"
import { TableSkeleton } from "@/components/table-skeleton"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { cn } from "@/lib/utils"

// The folder, the filter and the open object all live in the URL, so a view can be
// refreshed or shared and the browser's back button walks up the folders.
export function ObjectStorageBrowserPage() {
  const { bucketId = "" } = useParams()
  const { user } = useAuth()
  const isAdmin = user?.role === "admin"
  const [params, setParams] = useSearchParams()

  const bucketsQuery = useQuery({
    queryKey: objectStorageKeys.buckets,
    queryFn: objectStorageApi.listBuckets,
    enabled: isAdmin,
    retry: false,
  })
  const bucket = bucketsQuery.data?.find((b) => b.id === bucketId)
  const root = bucket?.root_prefix ?? ""
  const folder = params.get("prefix") ?? root
  const filter = params.get("filter") ?? ""
  const objectKey = params.get("object") ?? undefined

  const listing = useInfiniteQuery({
    queryKey: objectStorageKeys.listing(bucketId, folder + filter),
    queryFn: ({ pageParam }) =>
      objectStorageApi.listObjects(bucketId, folder + filter, pageParam),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_page_token || undefined,
    enabled: Boolean(bucket),
    retry: false,
    // Each listing is audited; the refresh button is how to ask for a new one.
    staleTime: 60_000,
    refetchOnWindowFocus: false,
  })
  const folders = listing.data?.pages.flatMap((p) => p.folders) ?? []
  const objects = listing.data?.pages.flatMap((p) => p.objects) ?? []

  const update = (changes: Record<string, string | undefined>) => {
    const next = new URLSearchParams(params)
    for (const [name, value] of Object.entries(changes)) {
      if (value) next.set(name, value)
      else next.delete(name)
    }
    setParams(next)
  }

  const [draft, setDraft] = useState(filter)
  useEffect(() => setDraft(filter), [filter, folder])

  const folderLink = (prefix: string) =>
    `?${new URLSearchParams(prefix === root ? {} : { prefix })}`

  const loadError = bucketsQuery.error ?? listing.error
  const message = !isAdmin
    ? "该功能仅限管理员使用。"
    : bucketsQuery.isSuccess && !bucket
      ? "没有这个 bucket 配置，可能已被删除。"
      : undefined

  return (
    <div className="animate-enter flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0">
          <h1 className="text-2xl font-semibold">{bucket?.name ?? "对象存储"}</h1>
          <p className="text-muted-foreground text-sm break-all">
            {bucket ? `${bucket.bucket} · ${bucket.region} · ` : ""}
            <Link to="/object-storage" className="hover:text-foreground underline">
              全部 bucket
            </Link>
          </p>
        </div>
        {bucket ? (
          <div className="flex items-center gap-2">
            <form
              role="search"
              className="flex items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault()
                update({ filter: draft })
              }}
            >
              <Input
                type="search"
                value={draft}
                onChange={(e) => {
                  setDraft(e.target.value)
                  if (e.target.value === "" && filter) update({ filter: undefined })
                }}
                placeholder="文件名开头…"
                aria-label="按文件名开头过滤当前目录"
                className="w-44 sm:w-56"
              />
              <Button type="submit" variant="outline" size="icon" title="过滤" aria-label="过滤">
                <Search />
              </Button>
            </form>
            <Button
              variant="outline"
              size="icon"
              onClick={() => listing.refetch()}
              disabled={listing.isFetching}
              title="刷新"
              aria-label="刷新"
            >
              <RefreshCw className={listing.isFetching ? "animate-spin" : ""} />
            </Button>
          </div>
        ) : null}
      </div>

      {bucket ? (
        <Breadcrumbs
          rootLabel={root || bucket.bucket}
          root={root}
          folder={folder}
          href={folderLink}
        />
      ) : null}

      <Card className="py-0">
        <CardContent className="px-0">
          {message ? (
            <p className="text-muted-foreground p-10 text-center text-sm">{message}</p>
          ) : loadError && !listing.data ? (
            <p role="alert" className="text-destructive p-8 text-center text-sm">
              {loadError instanceof ApiError ? loadError.message : "加载失败"}
            </p>
          ) : !listing.data ? (
            <TableSkeleton rows={6} columns={3} />
          ) : folders.length + objects.length === 0 ? (
            <p className="text-muted-foreground p-10 text-center text-sm">
              {filter ? `没有以「${filter}」开头的文件或目录。` : "这个目录是空的。"}
            </p>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>名称</TableHead>
                  <TableHead className="w-28 text-right">大小</TableHead>
                  <TableHead className="hidden w-48 sm:table-cell">修改时间</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {folders.map((prefix) => (
                  <TableRow key={prefix}>
                    <TableCell className="whitespace-normal">
                      <Link
                        to={folderLink(prefix)}
                        className="flex items-center gap-2 font-medium hover:underline"
                      >
                        <Folder className="text-primary size-4 shrink-0" />
                        <span className="break-all">{prefix.slice(folder.length)}</span>
                      </Link>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-right">-</TableCell>
                    <TableCell className="text-muted-foreground hidden sm:table-cell">
                      -
                    </TableCell>
                  </TableRow>
                ))}
                {objects.map((o) => (
                  <TableRow key={o.key}>
                    <TableCell className="whitespace-normal">
                      <button
                        type="button"
                        onClick={() => update({ object: o.key })}
                        className="flex items-center gap-2 text-left hover:underline"
                      >
                        <File className="text-muted-foreground size-4 shrink-0" />
                        <span className="break-all">
                          {o.key.slice(folder.length) || o.key}
                        </span>
                      </button>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-right tabular-nums">
                      {formatBytes(o.size)}
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden tabular-nums sm:table-cell">
                      {formatTime(o.last_modified)}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {listing.data ? (
        <div className="flex flex-col items-center gap-2 text-sm">
          <p role="status" className="text-muted-foreground">
            已加载 {folders.length} 个目录、{objects.length} 个文件
            {listing.hasNextPage ? "，还有更多" : ""}
          </p>
          {listing.isFetchNextPageError ? (
            <p role="alert" className="text-destructive">
              {listing.error instanceof ApiError ? listing.error.message : "加载失败"}
            </p>
          ) : null}
          {listing.hasNextPage ? (
            <Button
              variant="outline"
              onClick={() => listing.fetchNextPage()}
              disabled={listing.isFetching}
            >
              {listing.isFetchingNextPage ? "加载中…" : "加载更多"}
            </Button>
          ) : null}
        </div>
      ) : null}

      {bucket ? (
        <ObjectStorageObjectDialog
          bucketId={bucketId}
          objectKey={objectKey}
          onClose={() => update({ object: undefined })}
        />
      ) : null}
    </div>
  )
}

function Breadcrumbs({
  rootLabel,
  root,
  folder,
  href,
}: {
  rootLabel: string
  root: string
  folder: string
  href: (prefix: string) => string
}) {
  const trail = [{ label: rootLabel, prefix: root }]
  let prefix = root
  for (const segment of folder.slice(root.length).split("/").slice(0, -1)) {
    prefix += `${segment}/`
    trail.push({ label: segment || "（空）", prefix })
  }
  return (
    <nav aria-label="目录路径">
      <ol className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        {trail.map((step, i) => {
          const current = i === trail.length - 1
          return (
            <li
              key={step.prefix}
              className={cn(
                "flex items-center gap-2",
                // The empty alternative text keeps the slash out of screen readers.
                i > 0 && "before:text-muted-foreground before:content-['/'_/_'']"
              )}
            >
              <Link
                to={href(step.prefix)}
                aria-current={current ? "page" : undefined}
                className={cn(
                  "break-all hover:underline",
                  current ? "font-medium" : "text-muted-foreground"
                )}
              >
                {step.label}
              </Link>
            </li>
          )
        })}
      </ol>
    </nav>
  )
}
