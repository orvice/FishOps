# FishOps 文档

FishOps 是一个基于 Go 和 Butterfly 应用框架构建的服务器监控服务。

项目的主要目标是：为服务器添加和管理监控配置，并对服务器暴露的网络服务进行 TCP、URL 和 TLS Port 探测。

所有监控业务配置都从 MongoDB 读取，包括 server、monitor、启停状态、探测参数和阈值。

## 文档目录

- [从 neo-line 升级](./rename-to-fishops.md) — 更名边界、升级与回滚清单、仓库外部署需调整项
- [功能说明](./features.md) — 当前已实现能力、规划功能和功能边界
- [监控配置](./monitoring-configuration.md) — MongoDB 中 Server、TCP、URL、TLS Port、SNI 和证书状态的配置模型
- [Grafana 告警 Webhook 接收与只读查询](./grafana-webhook-receiver.md) — 事件契约、可信 Server 映射、只读 Admin RPC / MCP、集合与索引、安全默认值、故障恢复与回滚
- [证书管理 — DNS 账户](./certificate-management-dns-accounts.md) — Cloudflare DNSProviderAccount 配置、权限与传播超时
- [注册商 — 域名 Nameserver 委派管理](./registrar-nameservers.md) — Porkbun 账户凭据、域名与 Nameserver 读取、准备/确认/提交/回读四步写入、六种结论与失败分类
- [对象存储 — Wasabi Bucket 浏览](./object-storage.md) — bucket 配置与只读 Key 权限、目录浏览与预览限制、presigned URL、审计字段、常见错误与实测方法
- [证书管理 — ACME Issuer](./certificate-management-issuers.md) — CertificateIssuer preset、EAB、ToS 与注册状态
- [证书管理 — 托管证书](./certificate-management-managed-certificates.md) — ManagedCertificate desired config、领域区别与 Pending Issue
- [证书管理 — 访问 Token 与 Server 分配](./certificate-management-access-tokens.md) — CertificateAccessToken 与 Server 授权
- [证书管理 — Server 分发](./certificate-management-server-distribution.md) — ServerCertificateService、限流与调用示例
- [证书管理 — Operation Lease 与多副本](./certificate-management-operation-lease.md) — Mongo lease、接管与 TXT 清理
- [证书管理 — 运维与默认值](./certificate-management-operations.md) — 默认值、Secret 假设、metrics 与 CA preset
- [证书管理 — 停用/吊销/回滚/删除](./certificate-management-destructive-operations.md) — 四类破坏性操作语义与约束
- [证书管理 — 首版范围外](./certificate-management-out-of-scope.md) — 明确不在首版内的能力边界
- [公网 IP 追踪与历史](./server-ip-history.md) — DDNS 观测、365 天保留、手动刷新、MCP 三工具权限与回滚
- [Server IP 轮换 — 契约、执行与运维](./server-ip-rotation.md) — 手动更换公网 IPv4 的状态机、存储约束、Protobuf 契约、异步执行与恢复、权限审计、界面、MCP 与运维
- [Server 操作历史](./server-operation-history.md) — 换 IP、SSH 与证书操作的只读时间线：数据来源、统一状态、按角色过滤、展示限制与回滚
- [自动化策略与审批 — 领域模型、存储、引擎与入口边界](./ip-rotation-automation-policy.md) — 四模式策略（默认关闭）、告警白名单匹配（空规则 fail-closed）、显式自动授权与配置版本绑定、单机/全局暂停、审批单状态机、`(server_id, episode_id)` 周期去重、脱敏决策审计、MongoDB 集合与索引、`IPRotationPolicyService` 全部 18 个 RPC 与 D5 权限矩阵、与 Webhook 解耦的异步消费管道、统一护栏管道与预演、发前二次重查（TOCTOU）、MCP 只读投影与零绕过、运行时装配与优雅停机、回滚
- [换 IP 自动化演练](./ip-rotation-rehearsal.md) — 示例告警、回放对比、单执行器与回滚测试
- [Kubernetes 多集群管理](./kubernetes-multi-cluster.md) — 集群连接由 Web 控制台管理并存于 MongoDB（三种互斥认证方式、`optional bool` TLS presence、`api_server` 可更新、热生效）、每集群独立凭据隔离、控制台/MCP 共享权限、`KubernetesClusterService` 与 `KubernetesService` 的权限分离、11 类资源只读查询、Workload→Pod 关联、关联 Events、Pod 当前/上次容器日志、写操作的服务端预检、PVC 与 Service 端点诊断、受控一次性 Job、容器内执行命令、注解过滤、临时修改与 `resource_version` 乐观并发、回读与手动恢复审计、控制台只读集群浏览器与防串集群切换、控制台写确认流与逐行路由 diff、集群连接管理界面、审计/MCP 页联动、最小权限 RBAC 示例、MCP JSON-RPC 调用示例、操作者真实环境验收步骤与验收追踪矩阵
- [CloudSigma Clark 只读接入与 PH1 预检](./cloudsigma-readonly-preflight.md) — 受保护凭据引用、Clark 区域与只读端点白名单、D4 预检口径、受控本地绑定配置、仅管理员 Admin API 与 3 个只读 MCP 工具、回滚说明
- [CloudSigma 受控换 IP 与恢复](./cloudsigma-controlled-change.md) — 停机、改网卡、开机、逐项验证的执行过程，不能发起的原因、故障处理、停用与回滚、上线前核实清单
- [领域术语（CONTEXT.md）](../CONTEXT.md) — ManagedCertificate、CertificateVersion 等 glossary
- [架构决策记录（ADR）](./adr/) — 明文 Secret、双版本模型、Server token、reconciler、IP 轮换槽位与不明结果、IP 轮换不在 MongoDB 保存授权材料、IP 轮换的至多一次执行与预检确认、Kubernetes 凭据只在部署环境按集群隔离（已被 ADR-0010 替代）、IP 轮换自动化的解耦消费与授权审批分离、Kubernetes 集群连接改由 Web 控制台管理并存于 MongoDB、容器内执行命令使用独立的 exec 权限、受控 Job 使用逐个授予的模板、按天归档到 S3 并在核对之后清理

## 当前应用基础

当前项目已经初始化了 Butterfly 服务，提供 MongoDB API，并运行后台探测调度器：

- 服务名称：`FishOps`（Butterfly `Service` 仍为 `neo-line`，它是 Consul 配置键和遥测 `service_name`）
- HTTP 框架：Gin，由 Butterfly `app` 管理
- 测试端点：`GET /ping`
- Connect gRPC-Web API：统一挂载在 `/api/grpc`
- AuthService：登录、登出和当前用户查询；除公开接口外，Connect API 通过 Bearer token 鉴权
- Web Dashboard：登录后通过 `/dashboard` 查看内部运维总览、异常监控、证书关注、最近审计和快捷入口
- Kubernetes 控制台：登录后通过 `/kubernetes` 在多集群间切换，浏览 11 类资源、从 Workload 下钻到 Pod、查看关联 Events 与容器当前/上一次日志；`admin` 可在容器内执行命令
- StatusService：状态页聚合视图；游客只看到公开项目，携带有效会话时同时返回「仅登录可见」的 Server 与 Monitor
- ServerService：Server 管理与健康聚合查询
- MonitorService：Monitor 管理、检查结果和 uptime 查询
- MonitorGroupService：Monitor Group 管理（含分组级告警策略，引用通知组派发）
- NotifyGroupService：可复用的 webhook / Telegram / Discord / Mastodon 通知组
- DNSProviderAccountService：Cloudflare DNS-01 账户管理（admin 专用；Token 验证后保存，读取接口脱敏）
- RegistrarService：注册商侧域名 Nameserver 委派管理（admin 专用，Porkbun）。账户凭据校验后保存且读取脱敏；域名列表与 Nameserver 实时读取；修改走「准备（只读）→ 控制台展示新旧差异 → 取消不写入 → 确认提交 → 回读核对」四步，回读结果区分已生效、回读不一致、提交失败、回读失败、未确认与无需变更；不涉及 A/AAAA/CNAME 等记录
- ObjectStorageService：Wasabi bucket 只读浏览（admin 专用）。目录列表、对象信息、文本预览与 presigned 下载；Secret 不回显，可用根前缀限制可读范围
- CertificateIssuerService：ACME Issuer 管理（admin 专用；异步注册、ToS 同意、Secret 脱敏）
- ManagedCertificateService：托管证书 desired config CRUD（admin 专用；创建后自动 Pending Issue；读取脱敏）
- CertificateAccessTokenService：按 Server 创建、列出、删除证书分发 token（admin 专用；明文 secret 仅创建时返回一次）
- ServerCertificateService：Server 侧 `ListCertificates` 与 `GetCertificateBundle`（Bearer `nlct_*` token 鉴权）
- ServerIPHistoryService：公网 IP 追踪与历史（admin 专用，全量 8 个方法；含 DDNS 配置、当前观测、分页历史、管理员手动刷新与 MCP 刷新授权管理）
- IPRotationService（admin 专用）：按 Server 手动更换公网 IPv4 的配置、预检、确认提交、进度、历史与人工核查；异步执行器保证每台服务器至多一次 POST，并把「服务商受理 / 公网 IP 变化 / DDNS 收敛 / 业务 HTTPS 恢复」分别记录
- KubernetesService：多集群 Kubernetes 访问底座。集群连接由 `admin` 在 Web 控制台（`/kubernetes/clusters`）管理并存于 MongoDB `kubernetes_clusters`（三种互斥认证方式：`kubeconfig`（可选 `kubeconfig_context`）、`api_server_token`、`api_server_client_cert`；凭据只写不回显，轮换/端点/TLS 变更探测失败不覆写），保存后立即热生效且不回退宿主机 kubeconfig；控制台 `admin` 读写并可执行命令、`k8s_operator` 读写、`k8s_viewer` 只读，而集群连接管理（`KubernetesClusterService`）严格 `admin` 独占；`ListClusters` 返回按调用者过滤的脱敏集群摘要；`ListResources` / `GetResource` / `ListResourceEvents` / `GetPodLogs` 提供 11 类资源只读查询、Workload→Pod 关联、关联 Events 与 Pod 当前/上次容器日志（注解经允许列表过滤，Secret 内容不可达）；`UpdateWorkloadImage` / `ScaleWorkload` / `RestartWorkload` / `UpdateIngress` 提供临时修改，全部必填 `resource_version`、冲突返回 `Aborted`、响应区分 API 受理与回读状态；`ExecPod` 在容器内执行一条非交互命令，要求独立的 `exec` 权限
- 管理控制台 Kubernetes 页面：`/kubernetes` 集群浏览器（顶栏「集群」入口），集群/资源类型/namespace 编码在 URL 中，切换集群时旧 namespace 与详情状态不残留，Query Key 含 `cluster_id` 与 `namespace`；提供 11 类资源列表与详情、Workload→关联 Pod 下钻、关联 Events 与 Pod 容器当前/上一次日志查看器
- 管理控制台 Kubernetes 写操作：Deployment/StatefulSet/DaemonSet 与现有 Ingress 的临时修改经「目标 + before→after 差异」确认弹窗后提交，携带 `resource_version`；提交后区分「API 已受理」与「回读的当前状态」（Workload 副本进度与 rollout、Ingress 已保存路由）；并发冲突提示「资源已被其他操作修改」并只提供重新加载；审计页展开 K8s metadata 与前后值供手动恢复，MCP 页列出 14 个 `k8s_*` 工具并管理 Token 的 `k8s_permission` / `allowed_clusters` / `allowed_job_templates`
- KubernetesJobTemplateService：`admin` 管理可通过 MCP 运行的一次性 Job 模板（控制台 `/kubernetes/clusters/job-templates`，存于 `kubernetes_job_templates`）
- MCP Kubernetes 工具：`k8s_list_clusters`、`k8s_list_resources`、`k8s_get_resource`、`k8s_list_events`、`k8s_get_pod_logs`、`k8s_update_workload_image`、`k8s_scale_workload`、`k8s_restart_workload`、`k8s_update_ingress`、`k8s_get_service_endpoints`、`k8s_list_job_templates`、`k8s_run_job`、`k8s_get_job_run`、`k8s_exec_pod`（四个写工具支持 `dry_run`；运行 Job 还需逐个授予模板；Token 需显式授予 `k8s_permission` 与 `allowed_clusters`；历史 Token 与静态 `MCP_AUTH_TOKEN` 默认 `none`）
- CloudSigma 只读预检（admin 专用，可选）：`/api/admin/cloudsigma` 下 3 个只读端点（服务器脱敏详情、IP 与订阅信息、PH1 换 IP 预检）与 3 个只读 MCP 工具；仅查询受控本地绑定文件声明的实例，默认关闭，不执行任何云端写入
- CloudSigma 受控换 IP（admin 专用，可选）：在维护窗口内为绑定实例重新分配动态地址或切换到已持有的静态地址；逐步落库，结果不明不重发，不强制断电；默认关闭，需在绑定文件中逐台启用
- AuditLogService：按来源、动作、资源、调用方、结果与时间范围查询操作审计日志
- DataService：Admin 专用的监控配置导入导出（单个 JSON 文件，支持 `MERGE` / `UPSERT` 与 `dry_run` 预检）
- Grafana 告警接收：`POST /api/webhooks/grafana` 接收 Grafana Unified Alerting 生命周期事件，独立 Bearer Token（可选强制 HMAC-SHA256 签名与时间戳窗）、Redis 限流与防重放、MongoDB 幂等去重落库；**只接收，不触发换 IP、不调用 Provider**
- GrafanaAlertService：Admin 专用的只读告警事件查询（`ListAlertEvents` / `GetAlertEvent` / `ListActiveAlerts` / `ListServerAlerts`），支持过滤与分页，返回严格脱敏
- MCP 只读告警工具：`list_alert_events`、`get_alert_event`、`list_active_alerts`、`list_server_alerts`（复用 MCP Token 鉴权）
- 探测调度器：随应用启动，每 `5s` 从 MongoDB 读取已启用的 monitor 并按各自间隔执行探测
- 默认 HTTP 服务端口：`8080`，由 Butterfly 提供
- Metrics 端口：`2223`，由 Butterfly 初始化流程提供
- MongoDB 连接：通过 Butterfly 配置 `store.mongo.<key>.uri` 初始化，默认应用侧使用 `primary` key
- MongoDB 数据库：通过应用配置 `mongo.database` 指定，默认 `neo_line`
- Redis 会话：通过 Butterfly 配置 `store.redis.<key>` 初始化，默认应用侧使用 `session` key 存储 Bearer token
- Admin 账户初始化：`ADMIN_PASSWORD`（必填，用于设置/轮换密码），`ADMIN_EMAIL`（可选，默认 `admin@neo-line.local`）

## 产品范围

FishOps 的核心监控能力包括：

- 添加和管理被监控的服务器
- 为每台服务器添加多个监控配置，配置统一存储在 MongoDB
- 监控普通 TCP 端口是否可连接
- 通过 URL 探测统一监控 HTTP 和 HTTPS 服务是否可访问
- 通过 TLS Port 探测监控 TLS 握手和证书状态
- 登录态 Web Dashboard 聚合展示服务器、监控项、异常状态、证书关注、审计日志与运维入口
- URL 和 TLS Port 探测支持自定义 SNI name
- 记录每个监控项的健康状态和检查结果
- 公开状态页，并支持把个别 Server 或 Monitor 设为「仅登录可见」：游客只看到公开项目，登录用户在同一首页看到全部项目（`visibility` 字段，见 `docs/monitoring-configuration.md`）
- 通过 monitor 分组聚合监控项并配置分组级告警策略，引用可复用通知组派发告警
- 通过 Connect API、MCP 工具和 Web 控制台服务器详情页使用本地 SSH 私钥连接服务器并执行远程命令（`SshService.Exec` / `ssh_exec`），并提供基于 Redis 的 MCP 异步长命令工具（`ssh_exec_start` / `ssh_job_get` / `ssh_job_cancel` / `ssh_job_list`）
- 记录并查询 Connect API 和 MCP 操作的审计日志（`audit_logs` collection / `AuditLogService.ListAuditLogs` / Web 控制台「审计」页面）
- 可选按 UTC 日期把探测结果与审计日志归档到 S3 或 S3 兼容存储，并在核对归档文件之后从 MongoDB 清理超过保留期的数据（见[功能说明](./features.md#s3-归档与数据清理)）
- 接收 Grafana 告警生命周期事件（`firing` / `resolved` / `no_data` / `collection_error`），按生命周期幂等去重后落库，并通过 Admin Connect API 与 MCP 只读工具查询；无数据与采集错误严格隔离，绝不当作低流量
- 按 Server 追踪 DDNS 主机的 IPv4/IPv6 观测地址集合与变更历史（只读；仅 DNS 观测，不代表云端实际地址，绝不触发换 IP；历史默认保留 365 天；MCP `get_server_ip` / `list_server_ip_history` / `refresh_server_ip`）
- 导出和导入监控配置（站点设置、通知组、monitor 分组、server 与 monitor），用于备份、环境迁移和批量编辑（`DataService.ExportConfig` / `ImportConfig`，仅 Admin）

## 文档维护

本文档是持续演进的项目文档。新增、修改或移除功能时，需要同步更新相关文档。
