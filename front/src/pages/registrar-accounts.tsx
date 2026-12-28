import { useMemo, useState } from "react"
import { useQuery, useQueryClient, useMutation } from "@tanstack/react-query"
import { Globe2, KeyRound, Pencil, Plus, RefreshCw, Trash2 } from "lucide-react"
import { Link } from "react-router-dom"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import {
  registrarApi,
  registrarQueryKeys,
  type RegistrarAccount,
} from "@/lib/registrar-api"
import { useAuth } from "@/lib/auth"
import { formatTime } from "@/lib/format"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { RegistrarAccountForm } from "@/components/registrar-account-form"
import { TableSkeleton } from "@/components/table-skeleton"
import { Badge } from "@/components/ui/badge"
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

// Registrar accounts hold the API keys used for nameserver delegation. The page
// is admin-only in the product and the server enforces it independently: a
// non-admin sees an explanation rather than an empty list, so a 403 cannot be
// mistaken for "no accounts configured".
export function RegistrarAccountsPage() {
  const { user } = useAuth()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState("")
  const [formOpen, setFormOpen] = useState(false)
  const [editing, setEditing] = useState<RegistrarAccount | undefined>()
  const [deleting, setDeleting] = useState<RegistrarAccount | undefined>()
  const isAdmin = user?.role === "admin"

  const accountsQuery = useQuery({
    queryKey: registrarQueryKeys.accounts,
    queryFn: registrarApi.listAccounts,
    enabled: isAdmin,
    retry: false,
  })

  const accounts = accountsQuery.data?.accounts ?? []

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return accounts
    return accounts.filter(
      (a) =>
        a.name.toLowerCase().includes(q) ||
        (a.account_label ?? "").toLowerCase().includes(q)
    )
  }, [accounts, search])

  const deleteMutation = useMutation({
    mutationFn: (id: string) => registrarApi.deleteAccount(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: registrarQueryKeys.accounts })
      toast.success("注册商账户已删除")
      setDeleting(undefined)
    },
    onError: (err) => {
      toast.error(err instanceof ApiError ? err.message : "删除失败")
    },
  })

  if (!isAdmin) {
    return (
      <div className="animate-enter flex flex-col gap-6">
        <div>
          <h1 className="text-2xl font-semibold">注册商</h1>
          <p className="text-muted-foreground text-sm">
            注册商侧的域名 Nameserver 委派管理。
          </p>
        </div>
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
          <h1 className="text-2xl font-semibold">注册商</h1>
          <p className="text-muted-foreground text-sm">
            共 {accounts.length} 个注册商账户，用于查看域名与修改 Nameserver 委派
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            variant="outline"
            size="icon"
            onClick={() => accountsQuery.refetch()}
            disabled={accountsQuery.isFetching}
            title="刷新"
          >
            <RefreshCw className={accountsQuery.isFetching ? "animate-spin" : ""} />
          </Button>
          <Button
            onClick={() => {
              setEditing(undefined)
              setFormOpen(true)
            }}
          >
            <Plus />
            新增账户
          </Button>
        </div>
      </div>

      <Input
        placeholder="搜索名称或账户…"
        value={search}
        onChange={(e) => setSearch(e.target.value)}
        className="max-w-sm"
      />

      <Card className="py-0">
        <CardContent className="px-0">
          {accountsQuery.isLoading ? (
            <TableSkeleton rows={4} columns={6} />
          ) : accountsQuery.isError ? (
            <div className="text-destructive p-8 text-center text-sm">
              {accountsQuery.error instanceof ApiError
                ? accountsQuery.error.message
                : "加载失败"}
            </div>
          ) : filtered.length === 0 ? (
            <div className="text-muted-foreground flex flex-col items-center gap-2 p-10 text-center">
              <KeyRound className="size-8 opacity-50" />
              {accounts.length === 0 ? (
                <>
                  <span>尚未配置注册商账户</span>
                  <span className="text-xs">
                    添加 Porkbun API Key 后即可查看域名并管理 Nameserver。
                  </span>
                </>
              ) : (
                <span>没有匹配的账户</span>
              )}
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>名称</TableHead>
                  <TableHead>注册商</TableHead>
                  <TableHead>账户</TableHead>
                  <TableHead>权限</TableHead>
                  <TableHead>凭据</TableHead>
                  <TableHead>最近校验</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filtered.map((a) => (
                  <TableRow key={a.id}>
                    <TableCell className="font-medium">
                      <Link
                        to={`/registrar/domains?account=${encodeURIComponent(a.id)}`}
                        className="hover:underline"
                      >
                        {a.name}
                      </Link>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-sm">{a.provider}</TableCell>
                    <TableCell className="text-muted-foreground text-sm">
                      {a.account_label || "-"}
                    </TableCell>
                    <TableCell>
                      {a.nameserver_management_ready ? (
                        <Badge variant="secondary">可管理</Badge>
                      ) : (
                        <Badge variant="destructive" title="缺少 read 或 domains 权限">
                          权限不足
                        </Badge>
                      )}
                    </TableCell>
                    <TableCell className="text-muted-foreground text-sm">
                      {a.api_key_configured && a.secret_api_key_configured ? "已配置" : "不完整"}
                    </TableCell>
                    <TableCell className="text-muted-foreground text-sm">
                      {a.credentials_verified_at ? formatTime(a.credentials_verified_at) : "-"}
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-1">
                        <Button variant="ghost" size="icon" asChild title="查看域名">
                          <Link to={`/registrar/domains?account=${encodeURIComponent(a.id)}`}>
                            <Globe2 />
                          </Link>
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          onClick={() => {
                            setEditing(a)
                            setFormOpen(true)
                          }}
                          title="编辑名称或轮换凭据"
                        >
                          <Pencil />
                        </Button>
                        <Button variant="ghost" size="icon" onClick={() => setDeleting(a)}>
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

      <RegistrarAccountForm
        open={formOpen}
        onOpenChange={setFormOpen}
        account={editing}
      />
      <ConfirmDialog
        open={Boolean(deleting)}
        onOpenChange={(o) => !o && setDeleting(undefined)}
        title="删除注册商账户"
        description={`确定要删除「${deleting?.name}」吗？删除只移除 FishOps 中的凭据记录，不会修改 Porkbun 上的任何域名配置。`}
        pending={deleteMutation.isPending}
        onConfirm={() => deleting && deleteMutation.mutate(deleting.id)}
      />
    </div>
  )
}
