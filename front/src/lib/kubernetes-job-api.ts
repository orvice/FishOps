// Client for the admin-only KubernetesJobTemplateService. Running a template is an
// MCP operation; the console only decides what may run.
import { createClient } from "@connectrpc/connect"
import { timestampDate } from "@bufbuild/protobuf/wkt"

import { call, transport } from "@/lib/api"
import {
  KubernetesJobTemplateService,
  type KubernetesJobTemplate as PbTemplate,
} from "@/gen/neoline/v1/kubernetes_job_template_pb"

const client = createClient(KubernetesJobTemplateService, transport)

export interface JobTemplateInput {
  name: string
  description: string
  cluster_id: string
  namespace: string
  image: string
  command: string[]
  args: string[]
  service_account_name: string
  timeout_seconds: number
  enabled: boolean
}

export interface JobTemplate extends JobTemplateInput {
  id: string
  updated_at?: string
}

export const jobTemplatesQueryKey = ["kubernetes", "job-templates"] as const

function fromProto(template?: PbTemplate): JobTemplate {
  if (!template) throw new Error("服务端未返回 Job 模板")
  return {
    id: template.id,
    name: template.name,
    description: template.description,
    cluster_id: template.clusterId,
    namespace: template.namespace,
    image: template.image,
    command: template.command,
    args: template.args,
    service_account_name: template.serviceAccountName,
    timeout_seconds: Number(template.timeoutSeconds),
    enabled: template.enabled,
    updated_at: template.updatedAt
      ? timestampDate(template.updatedAt).toISOString()
      : undefined,
  }
}

function toProto(id: string, input: JobTemplateInput) {
  return {
    id,
    name: input.name,
    description: input.description,
    clusterId: input.cluster_id,
    namespace: input.namespace,
    image: input.image,
    command: input.command,
    args: input.args,
    serviceAccountName: input.service_account_name,
    timeoutSeconds: BigInt(input.timeout_seconds),
    enabled: input.enabled,
  }
}

export const jobTemplateApi = {
  list: () =>
    call(async () => {
      const res = await client.listKubernetesJobTemplates({})
      return res.templates.map(fromProto)
    }),
  create: (input: JobTemplateInput) =>
    call(async () => {
      const res = await client.createKubernetesJobTemplate({
        template: toProto("", input),
      })
      return fromProto(res.template)
    }),
  // The server ignores the cluster and namespace here: they are fixed on creation.
  update: (id: string, input: JobTemplateInput) =>
    call(async () => {
      const res = await client.updateKubernetesJobTemplate({
        template: toProto(id, input),
      })
      return fromProto(res.template)
    }),
  remove: (id: string) =>
    call(async () => {
      await client.deleteKubernetesJobTemplate({ id })
    }),
}
