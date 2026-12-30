import { useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { CircleAlert, LoaderCircle, Play } from "lucide-react"

import { ApiError } from "@/lib/api"
import { execPod } from "@/lib/kubernetes-api"
import type { KubernetesContainer, KubernetesPodExecResult } from "@/lib/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"

// The server defaults to 30 seconds and refuses more than 50.
const timeoutOptions = [10, 30, 50]

type CommandMode = "shell" | "argv"

// buildCommand turns the text box into the argument vector the server expects.
//
// The direct mode takes one argument per line instead of splitting on spaces, so an
// argument that contains spaces needs no quoting rules.
function buildCommand(mode: CommandMode, text: string): string[] {
  if (text.trim() === "") return []
  if (mode === "shell") return ["sh", "-c", text]
  return text.replace(/\n+$/, "").split("\n")
}

function OutputBlock({
  title,
  content,
  truncated,
}: {
  title: string
  content: string
  truncated: boolean
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <div className="text-muted-foreground flex items-center gap-2 text-xs">
        <span className="font-mono">{title}</span>
        {truncated ? (
          <Badge variant="outline" className="gap-1">
            <CircleAlert className="size-3" />
            已截断：服务端上限 1 MiB
          </Badge>
        ) : null}
      </div>
      <pre className="bg-surface-recessed max-h-[420px] overflow-auto rounded-md p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap">
        {content || <span className="text-muted-foreground">（无输出）</span>}
      </pre>
    </div>
  )
}

function ExecResult({ result }: { result: KubernetesPodExecResult }) {
  return (
    <div className="flex flex-col gap-3">
      <OutputBlock
        title="stdout"
        content={result.stdout}
        truncated={result.stdout_truncated}
      />
      {result.stderr ? (
        <OutputBlock
          title="stderr"
          content={result.stderr}
          truncated={result.stderr_truncated}
        />
      ) : null}
    </div>
  )
}

// KubernetesPodExec runs one command at a time in a container of this pod.
//
// It is not a terminal: there is no stdin and no session, so every run starts in the
// container's own working directory with nothing carried over from the last one.
export function KubernetesPodExec({
  clusterId,
  clusterName,
  namespace,
  podName,
  containers,
}: {
  clusterId: string
  clusterName: string
  namespace: string
  podName: string
  containers: KubernetesContainer[]
}) {
  // Only a running container can be entered; the server refuses the others.
  const running = containers.filter((entry) => entry.state === "running")

  const [selected, setSelected] = useState("")
  const [mode, setMode] = useState<CommandMode>("shell")
  const [text, setText] = useState("")
  const [timeoutSeconds, setTimeoutSeconds] = useState(30)

  // A container that stopped since it was picked falls back to one that still runs.
  const container = running.some((entry) => entry.name === selected)
    ? selected
    : (running[0]?.name ?? "")
  const command = buildCommand(mode, text)

  const mutation = useMutation({ mutationFn: execPod })
  const result = mutation.data

  return (
    <Card>
      <CardHeader>
        <CardTitle>执行命令</CardTitle>
        <p className="text-muted-foreground text-sm">
          在 <span className="font-mono">{clusterName}</span> /{" "}
          <span className="font-mono">{namespace}</span> /{" "}
          <span className="font-mono">{podName}</span>{" "}
          内执行一条非交互命令。命令会写入审计日志，请勿携带密钥。
        </p>
      </CardHeader>

      <CardContent className="flex flex-col gap-4">
        {running.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            该 Pod 没有运行中的容器，无法执行命令。
          </p>
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (command.length === 0 || mutation.isPending) return
              mutation.mutate({
                clusterId,
                namespace,
                podName,
                container,
                command,
                timeoutSeconds,
              })
            }}
          >
            <div className="flex flex-wrap items-end gap-4">
              <div className="flex min-w-[200px] flex-col gap-1.5">
                <Label htmlFor="k8s-exec-container">容器</Label>
                <Select value={container} onValueChange={setSelected}>
                  <SelectTrigger id="k8s-exec-container" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {running.map((entry) => (
                      <SelectItem key={entry.name} value={entry.name}>
                        {entry.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label id="k8s-exec-mode">方式</Label>
                <Tabs
                  value={mode}
                  onValueChange={(value) => setMode(value as CommandMode)}
                >
                  <TabsList aria-labelledby="k8s-exec-mode">
                    <TabsTrigger value="shell">通过 sh -c</TabsTrigger>
                    <TabsTrigger value="argv">直接执行</TabsTrigger>
                  </TabsList>
                </Tabs>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label htmlFor="k8s-exec-timeout">超时</Label>
                <Select
                  value={String(timeoutSeconds)}
                  onValueChange={(value) => setTimeoutSeconds(Number(value))}
                >
                  <SelectTrigger id="k8s-exec-timeout" className="w-[110px]">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {timeoutOptions.map((option) => (
                      <SelectItem key={option} value={String(option)}>
                        {option} 秒
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="k8s-exec-command">命令</Label>
              <textarea
                id="k8s-exec-command"
                value={text}
                onChange={(event) => setText(event.target.value)}
                aria-describedby="k8s-exec-command-hint"
                autoCapitalize="off"
                autoComplete="off"
                autoCorrect="off"
                spellCheck={false}
                placeholder={
                  mode === "shell" ? "ls -la /tmp | head" : "ls\n-la\n/tmp"
                }
                className="border-input focus-visible:border-ring focus-visible:ring-ring/50 field-sizing-content max-h-60 min-h-20 w-full rounded-md border bg-transparent p-3 font-mono text-xs shadow-xs outline-none focus-visible:ring-[3px]"
              />
              <p
                id="k8s-exec-command-hint"
                className="text-muted-foreground text-xs"
              >
                {mode === "shell"
                  ? "由容器内的 sh 解释，支持管道、通配符与变量。镜像没有 sh 时请改用「直接执行」。"
                  : "每行一个参数，第一行是可执行文件；不经过 shell，管道与通配符不生效。"}
              </p>
            </div>

            <div className="flex flex-wrap items-center gap-3">
              <Button
                type="submit"
                disabled={command.length === 0 || mutation.isPending}
              >
                {mutation.isPending ? (
                  <LoaderCircle className="animate-spin" />
                ) : (
                  <Play />
                )}
                {mutation.isPending ? "执行中…" : "执行"}
              </Button>
              <span className="text-muted-foreground text-xs">
                超时或离开页面不会终止容器内已启动的进程。
              </span>
            </div>
          </form>
        )}

        {/* Always mounted: a live region added together with its text is not
            announced. The output itself stays outside, since it can be 1 MiB. */}
        <div role="status" className="text-sm">
          {mutation.isError ? (
            <div className="text-destructive bg-destructive/10 rounded-md px-3 py-3">
              没有得到命令结果：
              {mutation.error instanceof ApiError
                ? mutation.error.message
                : "请求失败"}
            </div>
          ) : result ? (
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant={result.exit_code === 0 ? "secondary" : "destructive"}>
                退出码 {result.exit_code}
              </Badge>
              <span className="text-muted-foreground text-xs">
                容器 <span className="font-mono">{result.container}</span> · 用时{" "}
                {result.duration_ms} ms
              </span>
            </div>
          ) : null}
        </div>
        {result ? <ExecResult result={result} /> : null}
      </CardContent>
    </Card>
  )
}
