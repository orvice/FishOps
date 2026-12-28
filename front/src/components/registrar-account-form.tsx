import { useEffect, useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Eye, EyeOff } from "lucide-react"
import { toast } from "sonner"

import { ApiError } from "@/lib/api"
import { registrarApi, registrarQueryKeys, type RegistrarAccount } from "@/lib/registrar-api"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

interface RegistrarAccountFormProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  account?: RegistrarAccount
}

interface FormState {
  name: string
  api_key: string
  secret_api_key: string
}

function toFormState(account?: RegistrarAccount): FormState {
  return { name: account?.name ?? "", api_key: "", secret_api_key: "" }
}

function SecretInput({
  value,
  onChange,
  placeholder,
  id,
}: {
  value: string
  onChange: (v: string) => void
  placeholder?: string
  id?: string
}) {
  const [visible, setVisible] = useState(false)
  return (
    <div className="relative flex items-center">
      <Input
        id={id}
        type={visible ? "text" : "password"}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        className="pr-9"
        // The browser must not offer to remember or autofill an API key.
        autoComplete="new-password"
        spellCheck={false}
      />
      <button
        type="button"
        onClick={() => setVisible((v) => !v)}
        className="text-muted-foreground hover:text-foreground absolute right-2.5 focus:outline-none"
        tabIndex={-1}
        title={visible ? "隐藏" : "显示"}
      >
        {visible ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
      </button>
    </div>
  )
}

export function RegistrarAccountForm({
  open,
  onOpenChange,
  account,
}: RegistrarAccountFormProps) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<FormState>(toFormState(account))
  const isEdit = Boolean(account)

  useEffect(() => {
    if (open) setForm(toFormState(account))
  }, [open, account])

  const credentialsComplete =
    form.api_key.trim() !== "" && form.secret_api_key.trim() !== ""
  const canSubmit =
    form.name.trim() !== "" && (isEdit ? true : credentialsComplete)

  const mutation = useMutation({
    mutationFn: async () => {
      if (isEdit) {
        return registrarApi.updateAccount(account!.id, {
          name: form.name.trim(),
          api_key: form.api_key.trim() || undefined,
          secret_api_key: form.secret_api_key.trim() || undefined,
        })
      }
      return registrarApi.createAccount({
        name: form.name.trim(),
        api_key: form.api_key.trim(),
        secret_api_key: form.secret_api_key.trim(),
      })
    },
    onSuccess: (result) => {
      queryClient.invalidateQueries({ queryKey: registrarQueryKeys.accounts })
      toast.success(isEdit ? "注册商账户已更新" : "注册商账户已创建")
      // Scope advice is the one thing the operator must act on, so it is shown
      // rather than swallowed by the success toast.
      for (const warning of result.warnings) toast.warning(warning)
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
          <DialogTitle>{isEdit ? "编辑注册商账户" : "新增注册商账户"}</DialogTitle>
          <DialogDescription>
            配置 Porkbun API Key，用于读取域名列表与修改 Nameserver 委派。保存前会调用
            Porkbun 校验凭据；Key 只在提交时发送，不会回显。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="registrar-account-name">名称</Label>
            <Input
              id="registrar-account-name"
              value={form.name}
              onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
              placeholder="prod-porkbun"
            />
          </div>

          <div className="flex flex-col gap-1.5">
            <Label htmlFor="registrar-api-key">API Key</Label>
            <SecretInput
              id="registrar-api-key"
              value={form.api_key}
              onChange={(v) => setForm((f) => ({ ...f, api_key: v }))}
              placeholder={isEdit && account?.api_key_configured ? "已配置，留空表示不修改" : "pk1_…"}
            />
          </div>

          <div className="flex flex-col gap-1.5">
            <Label htmlFor="registrar-secret-key">Secret API Key</Label>
            <SecretInput
              id="registrar-secret-key"
              value={form.secret_api_key}
              onChange={(v) => setForm((f) => ({ ...f, secret_api_key: v }))}
              placeholder={
                isEdit && account?.secret_api_key_configured ? "已配置，留空表示不修改" : "sk1_…"
              }
            />
          </div>

          <p className="text-muted-foreground text-xs">
            Key 需要 <code className="font-mono">read</code> 与{" "}
            <code className="font-mono">domains</code> 权限，并且目标域名需在 Porkbun 开启 API
            Access。只修改名称不会重新校验凭据，也不会重新发送 Key。
          </p>
          {isEdit && (form.api_key.trim() !== "") !== (form.secret_api_key.trim() !== "") ? (
            <p className="text-xs text-amber-700 dark:text-amber-400">
              只填写一半时，另一半会沿用已保存的值，并以「新的一半 + 已存的另一半」组合校验。
            </p>
          ) : null}
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            disabled={!canSubmit || mutation.isPending}
            onClick={() => mutation.mutate()}
          >
            {mutation.isPending ? "校验中…" : isEdit ? "保存" : "创建"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
