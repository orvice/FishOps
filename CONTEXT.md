# FishOps 领域术语

本文档记录 FishOps 核心领域词汇，供代码、文档与 API 命名保持一致。

## CertificateInfo

**CertificateInfo** 是 **Monitor TLS 探测** 读到的对端证书公开元数据快照（subject、issuer、DNS names、serial、`not_before`、`not_after`、剩余天数等）。它嵌在 `monitors` 文档的 `certificate` 字段中，由调度器在 `url` / `tls_port` 探测成功后更新。

要点：

- 只反映 **线上已部署** 证书的观测结果，不含私钥或 desired config。
- 与 **ManagedCertificate** 生命周期完全独立；签发成功不等于 Monitor 已观测到部署成功。
- 健康语义使用 Monitor 的 `Healthy` / `Warning` / `Critical` / `Down` / `Unknown`，**不是** ManagedCertificate 的 `Missing` / `Valid` / `RenewalDue` / `Expired` / `Revoked`。

## CertificateIssuer

**CertificateIssuer** 是命名 ACME 签发账户配置，包含 CA preset 或自定义 Directory URL、联系邮箱、Terms of Service 同意记录、注册状态（Pending / Ready / Failed）、ACME account key、远端 account URI 与可选 EAB。Admin 通过 `CertificateIssuerService` 管理；仅注册成功且已持久化 account URI 的 **Ready** Issuer 可用于 ManagedCertificate 签发。

MongoDB collection：`certificate_issuers`。Secret（account key、EAB）以明文存储；`account_uri` 作为 Issue / Renew / Revoke 恢复 JWS `kid` 的内部字段持久化。这些字段均不通过读取接口、审计日志或运行日志返回。

## CertificateOperation

**CertificateOperation** 是一次 ACME 后台任务（Issue / Renew / Revoke）的持久化记录，包含类型、状态、attempt 次数、配置快照、lease 信息、错误摘要与时间戳。独立存储于 `certificate_operations` collection；同一 ManagedCertificate 同时最多一个运行中 Issue/Renew/Revoke operation。

要点：

- 运行中 operation 冻结签发字段快照；终态失败可手动重试创建 **新** operation。
- 首版不提供 Cancel；进程中断后 lease 到期由其他副本接管并增加 attempt。
- 每次 DNS-01 `Present` 成功后立即持久化 `pending_txt_records`，使传播等待期间中断也能由接管副本精确清理。
- Admin API 不返回 lease 字段与 `pending_txt_records`。

## CertificateVersion

**CertificateVersion** 是一次 **成功 ACME 签发** 得到的不可变 bundle：fullchain PEM、PKCS#8 私钥、签发参数快照、指纹、有效期与 staging 标识。同一 ManagedCertificate 在 MongoDB **单文档** 内最多保留 **active** 与 **previous** 两个完整版本；第三个成功版本激活时丢弃更老版本的本地 PEM（不向 CA 隐式吊销）。

Server 分发与 Admin bundle 下载均针对 **active**（或 Admin 指定的 previous slot），不暴露尚未发布的 desired config。

## CertificateAccessToken

**CertificateAccessToken** 是绑定单台 **Server** 的长期凭据，供 `ServerCertificateService` 列出获授权证书并下载 active bundle。Secret 格式为 `nlct_` 前缀加高熵随机值；MongoDB 仅存 SHA-256 hash、显示用 prefix 与元数据；明文 **仅在创建响应中返回一次**。

要点：

- 与 Admin session、MCP token **完全隔离**；鉴权路径独立。
- 名称在同一 Server 内唯一；可选 `expires_at`；吊销/删除后立即生效（不缓存）。
- Redis 按 token 限流 Server 分发（120 次/分钟）；Redis 故障 fail-open。

MongoDB collection：`certificate_access_tokens`。

## DNSProviderAccount

**DNSProviderAccount** 是可复用的 DNS-01 提供商凭据配置。Admin 在证书管理区域创建并维护 DNSProviderAccount，供后续 ManagedCertificate 引用同一组 Cloudflare API Token，以完成 ACME DNS-01 挑战。

要点：

- 首版仅支持 `provider: cloudflare`。
- 凭据保存在 MongoDB `dns_provider_accounts` collection；MongoDB 是权威来源。
- Cloudflare API Token 在创建或轮换前必须通过 Cloudflare verify API 验证；验证失败时不保存新 Token，轮换失败时旧 Token 继续有效。
- 读取接口只返回 `token_configured` 布尔值，不返回 Token 明文；更新时空 `api_token` 表示保留现有 Secret。
- `propagation_timeout_seconds` 控制 DNS 传播等待时间，默认 **120** 秒，有效范围 **30–900** 秒。
- DNS-01 默认在原始 `_acme-challenge.<domain>` 创建精确 TXT，避免把普通业务通配符 CNAME 误判为 ACME 委派；显式 CNAME 委派可通过 `LEGO_DISABLE_CNAME_SUPPORT=false` 全局启用。

与 Monitor 探测得到的 **CertificateInfo**（证书快照）不同：DNSProviderAccount 管理的是签发所需的 DNS 凭据，而不是观测到的线上证书元数据。

## RegistrarAccount

**RegistrarAccount** 是注册商侧的 API 凭据配置，用于读取账户下的域名并修改域名的 Nameserver 委派。首版仅支持 `provider: porkbun`，凭据为 API Key + Secret API Key。

要点：

- 凭据保存在 MongoDB `registrar_accounts` collection；MongoDB 是权威来源。
- 保存前调用 Porkbun `/ping` 校验；`scopes` 同时记录 `read` 与 `domains` 时标记 `nameserver_management_ready`，空 `scopes` 视为全权限 Key。
- 读取接口只返回 `api_key_configured` / `secret_api_key_configured`；更新时空凭据表示保留已存值，只改名不触发校验。
- 与 **DNSProviderAccount** 正交：后者是 ACME DNS-01 的 DNS 服务商凭据（Cloudflare），前者是注册局侧的委派管理凭据。

## RegistrarNameserverChange

**RegistrarNameserverChange** 是一次已评审待提交的 Nameserver 变更计划，是注册商侧唯一的写入授权载体。

要点：

- `Prepare` 只读取当前集合并保存计划（`previous_nameservers`、`desired_nameservers`、`no_change`、`expires_at`），不写注册商。
- 计划 15 分钟过期、单次使用、绑定发起人邮箱；取消只作废计划，不联系注册商。
- `Apply` 用计划中记录的 `desired_nameservers` 写入，而不是请求体中的值，因此被评审的差异与实际写入的差异必然一致。
- 提交后必定回读，结论为 `APPLIED` / `APPLIED_READBACK_MISMATCH` / `APPLY_FAILED` / `READBACK_FAILED` / `UNCONFIRMED` / `NO_CHANGE`；只有 `APPLIED` 视为已核实。
- Nameserver 是 **无序集合**：比较、去重与展示均按集合处理。

## ObjectStorageBucket

**ObjectStorageBucket** 是一个可在控制台浏览的 Wasabi bucket 配置，包含区域、bucket 名称、Access Key 和可选的根前缀。FishOps 对它只读。

要点：

- 保存在 MongoDB `object_storage_buckets` collection；Secret 明文存储，读取接口只返回 `secret_access_key_configured`。
- `root_prefix` 是读取边界：前缀之外的对象在访问 Wasabi 之前就被拒绝。
- 与 **ArchivePart** 无关：归档使用 Butterfly 的 `store.s3` 配置，不读取这里的配置。可以把归档 bucket 也加进来，用于浏览归档文件。

## ArchivePart

**ArchivePart** 是一个集合某个 UTC 日期的归档文件记录，保存在 MongoDB `archive_parts`。只有 `monitor_results` 与 `audit_logs` 会被归档。

要点：

- 文件写入 S3 后不会被覆盖或删除。
- 删除前会重新下载文件核对，并先写入 `purge_started_at`；写入之后这条记录不会再作废。`purged_at` 表示清理已结束。
- 一天通常只有一个 part；归档之后才写入的文档，要等当天清理过之后才会进入下一个 part。保留天数为 0 时不清理，这些文档只留在 MongoDB。
- 决策见 [ADR-0014](./docs/adr/0014-archive-before-purge.md)。

## ManagedCertificate

**ManagedCertificate** 是 Admin 配置的 **期望证书**（desired config）：有序域名、CertificateIssuer、DNSProviderAccount、密钥类型、自动续期策略、NotifyGroup 与 Server 分配。它在同一 MongoDB 文档中原子维护 **active** 与 **previous** 两个 **CertificateVersion**，并关联 CertificateOperation 与通知节流状态。

要点：

- `name` 全局唯一；`domains` 第一个为主域名，其余为 SAN（≤100）。
- 修改签发字段只更新 desired config；必须显式 Issue（或创建时自动首次 Issue）才向 CA 下单。
- `active_validity`（Missing / Valid / RenewalDue / Expired / Revoked）与 operation 状态、`auto_renew_enabled` 正交。
- 私钥与 PEM 存在嵌套版本字段中；API 响应脱敏。

MongoDB collection：`managed_certificates`（active/previous **不** 拆为独立 collection）。

## AlertEpisode

**AlertEpisode** 是 Grafana 告警的一个**生命周期周期**（从首次 `firing` 到最终 `resolved`），以 `episode_id`（`gaep_<sha256(source_id, fingerprint, starts_at_utc)[:24]>`）为唯一标识。同一周期的重复 `firing` 与最终 `resolved` 共享同一个 `episode_id`，这是下游按生命周期去重的唯一依据。

要点：

- 存储于 MongoDB `grafana_alert_episodes`，保存周期当前快照（状态、信号类型、映射结果、起止时间、投递计数）。
- `state` 与 `signal_kind` **正交**，必须同时判断：`state=firing` 只可能由 `signal_kind=metric_alert` 产生。
- 单调性：`resolved`（rank 2）之后任何活动态（rank 1）都不可能覆盖它；活动态之间（`firing` / `no_data` / `collection_error`）可以互相推进，因为数据恢复是真实的状态变化。
- 只读查询入口：`GrafanaAlertService.ListActiveAlerts` / `ListServerAlerts` 与 MCP `list_active_alerts` / `list_server_alerts`。

与 **CertificateInfo**、**ManagedCertificate** 无关：告警周期描述的是 Grafana 规则的生命周期，不是证书观测结果或签发配置。

## NormalizedAlertEvent

**NormalizedAlertEvent** 是**一次状态迁移**的脱敏、归一化记录，以 `event_id`（`gaev_<sha256(episode_id, state[, ends_at])[:24]>`）为唯一标识，语义幂等键为 `dedup_key`（`gadk_<sha256(episode_id, state)[:24]>`）。

要点：

- 存储于 MongoDB `grafana_alert_events`，`event_id` 与 `dedup_key` 均有唯一索引。
- 只包含白名单字段：脱敏标签、截断摘要（≤512 字符）、纯数值 `values`、载荷 SHA-256。**永不**包含请求头密钥、原始请求体、URL query 或 userinfo。
- `disposition`（`created` / `deduplicated` / `stale_out_of_order` / `stale_episode`）是**单次投递的裁决结论**，用于指标与处理结果，不落库、不通过只读接口返回。
- 因 `resolved` 的 `event_id` 关联 `ends_at`，同一周期不同 `endsAt` 的重复 `resolved` 会有不同 `event_id`，去重必须以 `dedup_key` 为准。
- `IsActionableAlert()` 是唯一允许触发自动化动作的判定入口，要求 `state=firing` + `signal_kind=metric_alert` + `mapping_status=resolved` + 非空 `server_id` 同时成立。

## GrafanaServerMapping

**GrafanaServerMapping** 是 `grafana_server_mappings` 集合中的一行：把某个 Grafana 标签键值对（如 `node=tw1`）精确映射到一台 Server。它是可信 `server_id` 解析的第二条白名单路径（第一条是 `labels.server_id` 直连）。

要点：

- 唯一键 `(label_key, label_value)`；映射目标 `server_id` 在每次解析时**实查** `servers`，不缓存。
- 只表达登记关系，不缓存 Server 元数据，避免「映射有效但 Server 已删」的陈旧副本。
- 严禁按 Server 名称或主机名模糊匹配，也严禁自动创建 Server。
- 当前**无管理 API 或 MCP 工具**，需直接维护集合。

## ServerIPTracker

**ServerIPTracker** 是按 Server 追踪一个 DDNS 主机名的观测配置与状态：DDNS 主机、采样间隔、启停标志、**最后一次有效**的 IPv4/IPv6 地址集合、观测健康（`Unknown` / `Healthy` / `Error`）、连续失败次数、错误摘要、观测/成功时间、DNS TTL 与下次采样时间。

要点：

- 每 Server **至多一条**（`server_ip_trackers` collection，`server_id` 唯一索引）。
- 记录的是 **DNS 观测值**，**不是**云端实际公网地址；**绝不触发换 IP**。
- **永久保留最后有效值**：历史记录因保留期过期后，当前地址仍可读。
- 失败观测只更新健康与错误摘要，**从不覆盖** `ipv4_addresses` / `ipv6_addresses` / `last_success_at` / `last_ttl_seconds`。
- 多副本通过 `lease_owner` / `lease_expires_at` / `version` 做原子租约与 CAS；这些字段不对 API 暴露。

与 **Server** 的关系：通过 `server_id` 单向引用，**不修改** `servers` 文档结构与 `server.proto`。删除 Server 时级联删除 tracker。

## ServerIPHistoryEntry

**ServerIPHistoryEntry** 是一次 DDNS 地址集合变更的不可变记录：变更前后的 IPv4/IPv6 集合、观测 TTL、观测时间、`change_source` 与只读预留的 `operation_id`。

要点：

- 仅在规范化后的地址集合（排序去重、忽略乱序）**首次建立或实际变化**时追加；重复采样不写行。
- 客户端**不能**新增、修改或删除历史；`change_source` 恒为 `Unknown`（DNS 采样无外部证据），`operation_id` 采样永远为空。
- 历史存于独立 `server_ip_history` collection，带 `observed_at` 上的 TTL 索引，**默认保留 365 天**（可配置 `ip_history.retention_days`）。
- 删除 Server 时级联删除其历史。

## IPRotationConfig

**IPRotationConfig** 是一台 Server 的公网 IPv4 轮换配置（Provider 类型、端点、凭据引用、超时、成功状态码、DDNS 名、互斥组与换 IP 后验证参数）。每台 Server 一份，以 `server_id` 关联，存于 `ip_rotation_configs`，不写入通用 `Server` 文档。

要点：

- 不保存授权材料（ADR-0006）：没有内联凭据，授权只能经 `credential_ref` 从运行时 Secret 存储解析；`endpoint_url` 与 `verify_https_url` 都只是不带 userinfo / query / fragment / token 的位置，读取只返回 `endpoint_configured`、`endpoint_host`、`verify_https_configured`、`verify_https_host` 与 `credential_ref`。
- `revision` 每次变更加一；操作在授权时记录所用 revision，执行前再比对一次。
- 首版只有手动触发，没有自动触发开关。
- 执行只接受已存配置绑定（`httppost.Binding`）：调用方不能提供 URL、Host 或 Header；两台 Server 各用各自的绑定与凭据。
- `rotation_group` 把同一物理机的多个逻辑入口归到一个 **轮换槽位**，槽位是互斥的最小单位（见 [ADR-0007](./docs/adr/0007-ip-rotation-at-most-once-execution.md)）。

## IPRotationOperation

**IPRotationOperation** 是一次公网 IPv4 轮换尝试的脱敏历史记录，含冻结的授权快照、幂等键、前后 IP、执行状态、逐项验证与受限的错误码 / 摘要。状态为 `accepted`、`changed`、`unchanged`、`failed`、`service_unrecovered`、`outcome_unknown`、`recovery_failed`。

要点：

- 只有 `changed` 是成功：地址变化且所有已配置验证通过。HTTP 2xx 只是「服务商已受理」。
- `accepted` 与 `outcome_unknown` 占用该槽位唯一的进行中位置；未解决的不明结果会阻止新的轮换。
- `execution_state`（`pending_dispatch` / `dispatching` / `verifying` / `finished`）是至多一次投递的标记；`dispatching` 永不重发，只能只读核查。
- 从不保存端点、凭据、请求体或原始 Provider 响应。
- 与 **CertificateOperation** 独立：不使用 lease，也不共享状态定义。

## IPRotationConfirmation

**IPRotationConfirmation** 是预检产生、提交消费的短期一次性确认，绑定 Server、当前 IPv4、配置版本、轮换槽位与确认的人类管理员。存于 `ip_rotation_confirmations`，默认 120 秒有效，TTL 索引自动过期；`consumed_at` 以 compare-and-set 设置，因此同一份确认只能提交一次。MCP 提交必须携带由人类管理员创建的确认，token 不能自行授权。

## IPRotationCurrentIP

**IPRotationCurrentIP** 是 Server 当前记录的公网 IPv4 及可信度（`unset` / `confirmed` / `unverified`）。只有 `confirmed` 且与请求中的 `expected_current_ip` 一致时才允许提交轮换；结果不明或恢复失败后变为 `unverified`，需管理员重新确认。

## IPRotationPolicy

**IPRotationPolicy** 是一台 Server 的告警驱动自动化策略，存于 `ip_rotation_policies`（`server_id` 唯一）。模式为 `disabled`（默认）、`notify_only`、`require_approval`、`automatic`；**无策略文档等价于 `disabled`**，因此 TW1 / VN1 / PH1 默认关闭。

要点：

- 匹配规则是白名单（`alert_names` / `rule_uids` / `match_labels`），**空规则集永不匹配**（fail-closed）；已配置类别必须全部命中，新增类别只收窄范围。
- `max_event_age_seconds` 默认 **300**（60–3600）；`approval_ttl_seconds` 默认 **900**（60–86400）；`require_ip_tracker_healthy` 可选，默认关闭，且只对两个 acting 模式有意义。
- `notify_group_ids` 复用既有 **NotifyGroup**；删除通知组时级联 `$pull`，但策略本身及其匹配规则不受影响。
- **单机暂停是策略字段而不是删除**：暂停不丢失 mode 与匹配规则，恢复后行为与暂停前一致；恢复时清空暂停元数据。
- `revision` 每次写操作递增，是乐观并发（CAS）令牌。

## IPRotationAutoAuthorization

**IPRotationAutoAuthorization** 是 `mode=automatic` 所需的**显式、可撤销**许可，独立存于 `ip_rotation_auto_authorizations`（`server_id` 唯一），与策略文档**正交**。

要点：

- 记录 `granted_by`（必须是真实人类管理员）、`granted_at`、可选 `expires_at`、`revoked_at` / `revoked_by` / `revoke_reason`、`reason`。
- `bound_config_revision` 绑定授予时的 **IPRotationConfig** revision：配置一变更，授权立即失配，无需改写授权文档。
- 状态是**派生值**（`active` / `missing` / `revoked` / `expired` / `revision_mismatch`），不是存储字段，因此撤销与配置变更即时生效。
- **撤销后立即 fail-closed 阻断执行，且不丢失已配告警匹配规则**——授权与策略是两份文档，撤销只动授权。
- 重复撤销幂等并保留原撤销人；重新授予总是绑定当前配置版本。

## IPRotationGlobalPause

**IPRotationGlobalPause** 是 `ip_rotation_policy_global` 中的**单文档**全局紧急停止（固定 `_id = "global"`），对所有 Server 的自动化一次性生效。它是紧急操作，因此 `expected_revision` 可选：不指定表示「无论当前是什么版本都要停」，写入是**无条件 `$inc` upsert**（不是读改写 CAS），所以多名操作者同时按下停止一定全部成功；指定 revision 时才走真正的 compare-and-set，陈旧 revision 会被如实拒绝。

## IPRotationPolicyReadStore

**IPRotationPolicyReadStore** 是自动化策略的**只读投影**，MCP 工具拿到的就是这个类型。它**没有任何写方法**，因此「MCP 不能改策略、授自动授权、批审批」是类型层面的保证，而不是纪律约定。`store.ReadOnlyIPRotationPolicy` 负责投影，并能穿透状态页缓存包装器（生产环境所有 handler 都经由该包装器，缺少转发会让整个只读面误报「不可用」）。

## IPRotationApprovalRequest

**IPRotationApprovalRequest** 是一次冻结的人工裁决，存于 `ip_rotation_approvals`，状态机为 `pending → approved | rejected | expired | cancelled`，`pending` 是唯一非终态且终态不可逆。

要点：

- 创建时冻结 `server_id`、`episode_id`、`event_id`、`policy_revision`、`config_revision`、`expected_current_ip`、脱敏摘要与 `expires_at`，使后续配置变更不能悄悄改掉已批准的目标。
- `(server_id, episode_id)` 唯一索引：同一告警生命周期至多一张审批单。
- 裁决是 CAS（`status=pending` 且 `expires_at>now`）；到期未裁决的 `pending` 在读取时 CAS 落为 `expired`，审计总能解释它为何不再可裁决。
- 一次审批只允许一次执行：`operation_id` 由 CAS 占用，占用后不可重复。

## IPRotationPolicyEpisodeClaim

**IPRotationPolicyEpisodeClaim** 是一个告警生命周期在一台 Server 上的**至多一次**占坑记录，存于 `ip_rotation_policy_episodes`，唯一索引 `(server_id, episode_id)` 是数据库层的权威防线（不是进程内锁）。不同 Server 的同名 `episode_id` 相互独立；同一周期在同一 Server 上至多产生一次决策/审批/执行。

## IPRotationPolicyDecision

**IPRotationPolicyDecision** 是一次策略评估的脱敏审计记录，存于 `ip_rotation_policy_decisions`。只存白名单字段（`decision_id`、`server_id`、`episode_id`、`event_id`、`mode`、`dry_run`、`outcome`、`reason_code`、两个 revision、`expected_current_ip`、`approval_id`、`operation_id`、`summary`、`decided_at`）。

`summary` 与原因在写入前**强制**经 `iprotation.RedactSummary`（URL、`Bearer` 值、`api_key`/`token` 形态键值、长随机串一律替换，上限 256 字符）。**绝不**保存原始告警体、凭据或端点 URL。

## IPRotationAutomationConsumer

**IPRotationAutomationConsumer** 是**与 Webhook 接收器彻底解耦**的后台 worker（`internal/iprotation/policy/automation`）：按 `received_at` 游标扫描已落库的 `grafana_alert_events`，逐条交给评估引擎。

要点：

- 接收器**不参与**策略判定，落库即返回 `202`；唯一的耦合是可选的非阻塞 `WakeupSink`，它只发 wakeup 信号、永不返回错误、永不执行动作，且信号合并（突发投递不堆积）。
- 游标存于 `ip_rotation_policy_consumer_cursor`（固定 `_id = "consumer"`，`revision` CAS），是**性能提示而非正确性机制**：丢失/回退/争用只会重复扫描，而重复评估同一 `(server_id, episode_id)` 是 no-op（权威防线是周期唯一占坑）。
- 单个不可读事件只记日志并继续，避免一条 poison 事件阻塞其余告警。

## IPRotationAutomationGuard

**IPRotationAutomationGuard** 是 `executor` 在**领取 dispatch 标记之前**调用的发前二次重查，用于闭合「决策」到「POST」之间的 TOCTOU 窗口。

要点：

- 重查：关联周期仍为活动 `firing`、同机无新增断采、全局/单机暂停均未开启、`automatic` 操作要求策略仍为 `automatic` 且 `policy_revision` 未变、`approval` 操作要求审批单仍为 `approved`、事件未超期。
- 拦截时以 `status=failed` + `error_code=automation_blocked` + `expected_execution_state=pending_dispatch` CAS 结束：**绝不发送 POST，也绝不消耗 dispatch 标记**，槽位随即释放。
- **nil guard 为 fail-closed**：未安装策略层时自动化操作不会被派发。
- 手动触发（`trigger.IsAutomated()` 为假）**完全不经过**该护栏，行为与引入自动化前逐字节一致。

## Visibility

**Visibility** 是 Server 和 Monitor 上的状态页可见性设置，取值 `public`（默认，游客和登录用户均可见）或 `login_required`（仅登录可见）。

要点：

- 游客只看到「公开 Server 下的公开 Monitor」；`login_required` 的 Server 对其下所有 Monitor 生效，即使 Monitor 自身是 `public`。
- 由服务端按每次请求的有效会话判定；只影响状态页（`StatusService.GetStatusOverview`）和 MCP `get_status_overview`，不影响探测、健康计算、历史写入与告警。
- 历史记录无该字段，按 `public` 处理；创建时省略为 `public`，更新时省略保留现有值。

## KubernetesCluster

**KubernetesCluster** 是一个可在 FishOps 中访问的 Kubernetes 集群连接。它由 `admin` 在 Web 控制台（`/kubernetes/clusters`）管理，持久化在 MongoDB 的 `kubernetes_clusters` 集合中，包含唯一 `id`（不可变 slug）、展示名 `name`、启用开关 `enabled` 与**互斥**的认证方式之一：`kubeconfig`（+ 可选 `kubeconfig_context`）、`api_server_token`，或 `api_server_client_cert`（mTLS）。

要点：

- 集群连接是**运行期数据**，存于 MongoDB 并在创建/更新/轮换/启停/删除后**立即热生效**，无需重启。`config.yaml` 的 `kubernetes.clusters` 静态配置段已移除，不保留兼容路径。
- 凭据以明文字段存于 MongoDB（沿用 [ADR-0001](./docs/adr/0001-plaintext-secrets-in-mongodb.md)），全部 `json:"-"`；读接口**只返回布尔派生值**（`credential_configured` / `ca_configured`）。凭据不进入响应、错误、结构化日志、审计、S3 归档或 `DataService` 配置导出。
- 每个集群构建独立的 REST config 与 `Clientset`；凭据不跨集群复用，**不回退**宿主机 `~/.kube/config` 或 `KUBECONFIG`。
- 凭据缺失、来源互斥冲突、`id` 缺失或重复、context 不存在时该集群 **fail-closed**（该集群不可用），其他集群与服务不受影响。
- 对外只暴露脱敏摘要：`id`、`name`、`server_host`（去掉 userinfo/path/query 的 `scheme://host`）。
- **只有 `admin` 能管理集群连接**（`KubernetesClusterService` 独占）；`k8s_operator` / `k8s_viewer` 只能访问集群资源（`KubernetesService`），MCP Token 两者皆不可管理连接。
- 禁止服务端本地文件路径与环境变量名；kubeconfig 扫描整个文档，拒绝 `exec` / `auth-provider` / `tokenFile` / 本地证书路径。凭据留空保留、轮换失败不覆写。
- `insecure_skip_tls_verify` 在请求中具备 presence（proto3 `optional bool`）：未传 = 保持已存值且不探测；传不同值 = 一次 TLS 变更并探测。
- 代码只能保证每个集群只使用**自己声明**的凭据；无法阻止管理员把两个集群配成指向同一集群的两份凭据 —— 这是已知边界，记录于 [ADR-0010](./docs/adr/0010-kubernetes-clusters-console-mongodb.md)（承接已被替代的 ADR-0008 的同一条边界）。

## KubernetesResource

**KubernetesResource** 是本功能可读的**封闭类型集合**中的一项：集群级 `Namespace`、`Node`，命名空间级 `Deployment`、`StatefulSet`、`DaemonSet`、`Job`、`CronJob`、`Pod`、`Service`、`Ingress`、`PersistentVolumeClaim`，共 11 类。

要点：

- 类型是**封闭集合**，未识别的类型直接拒绝，不透传给 dynamic client。`Secret` 与 `ConfigMap` **刻意不在集合内**，因此 API 没有任何路径读取配置材料——这是结构性保证，而非依赖记得脱敏。
- 命名空间级资源必须显式传 `namespace`；集群级资源**带上** `namespace` 也会被拒绝，而不是静默忽略。
- 详情按类型返回一个专属块（workload / pod / service / ingress / node / namespace / job / cron_job / persistent_volume_claim），外加 `related_pods`（工作负载经所有权链解析的 Pod，或使用某个 PVC 的 Pod）。
- 详情中的 `annotations` 是**过滤后**的子集：先按允许前缀列表，再对 key 中命中 `secret` / `token` / `password` 等标记的项做二次拦截。
- Ingress 的 `tls` 只包含 Secret 的**引用名**，Secret 内容从不读取。

## KubernetesPrincipal

**KubernetesPrincipal** 是控制台会话与 MCP Token 共享的身份，把「谁、从哪来、能做什么、能访问哪些集群」收敛到一处，使 Connect RPC 与 MCP 工具的授权、审计与响应读取同一组字段。

要点：

- 权限是**有序阶梯** `none` < `read` < `write` < `exec`，高级别包含低级别。`exec` 单独成级，因为容器内的命令能读到环境变量和挂载的 Secret。
- 控制台角色映射：`admin` 为 `exec`，`k8s_operator` 为 `write`，`k8s_viewer` 为 `read`，其他角色为 `none`。`KubernetesService` 例外于「admin 独占」规则，改由该阶梯判定。
- MCP Token 的 `k8s_permission`（`none`/`read`/`write`/`exec`）与 `allowed_clusters` 从**存储的 Token 记录**在认证时解析，**不从请求参数解析**。
- fail-closed 默认：历史 Token（字段缺失）、静态 `MCP_AUTH_TOKEN`、匿名本地开发路径一律 `none`。
- `allowed_clusters` 为空表示**没有**集群，**不是**通配；`*` 表示全部启用集群，必须显式授予。
- 权限与集群列表是**两个独立维度**：`none` 即使配了 `*` 也拒绝。
- `allowed_job_templates` 是第三个维度：任何权限级别都不包含 **KubernetesJobTemplate**，没有通配。控制台会话没有模板授权。

## KubernetesPodExec

**KubernetesPodExec** 是在一个运行中的容器内执行的**一条非交互命令**，结果是 stdout、stderr 与退出码。它不是终端：没有 stdin、TTY 和会话。

要点：

- 非零退出码是**结果**，不是错误。
- 命令是参数数组，不经过 shell。
- 超时或断线只表示**不再等待**，命令可能仍在容器内运行；此时审计 `result` 为 `unknown`，不自动重试。
- 决策见 [ADR-0012](./docs/adr/0012-kubernetes-pod-exec.md)。

## KubernetesJobTemplate

**KubernetesJobTemplate** 是管理员批准的一次性 Job，固定了集群、命名空间、镜像、命令、参数、ServiceAccount 与超时。MCP Token 被逐个授予后可以运行它，但不能改动其中任何内容。

要点：

- 保存在 MongoDB `kubernetes_job_templates`；只有 `admin` 能管理。
- 集群与命名空间创建后不能修改，因为 Token 按模板 id 授权。
- 决策见 [ADR-0013](./docs/adr/0013-kubernetes-job-templates.md)。

## KubernetesJobRun

**KubernetesJobRun** 是运行一次 **KubernetesJobTemplate** 的请求，保存在 MongoDB `kubernetes_job_runs`，包含当时的模板内容。

要点：

- id 由集群、命名空间与幂等键得出，同一个键最多创建一个 Job。
- `submitted_at` 为空表示集群还没有确认过这个 Job（`unconfirmed`），不等于没有创建。
- 已确认的运行不会重新创建，即使 Job 已被清理（`gone`）。
- `replayed` 表示这次请求没有新建 Job，不表示请求失败。

## KubernetesWriteOutcome

**KubernetesWriteOutcome** 是一次临时修改的结果，显式分成两半：**API 受理结果**（`accepted`、写入后的 `resource_version`、`generation`、`observed_generation`）与**立即回读的对象当前状态**（`object`，以及 Workload 的 `rollout` 进度）。

要点：

- 两半**不合并**。Deployment 更新是即时受理的，但其 Pod 可能数分钟才滚动完成；合并的响应会让调用者以为 rollout 已结束。
- **服务端预检**（`dry_run`）不是写入：`accepted` 为 false，也没有 `object` 与 `rollout`，只有字段差异。
- `traffic_verified` **恒为 false**：本接口从不声称流量已切换，只有操作者能验证。
- `note` 字段用一句话说明「受理 vs 已观测」的区别，使渲染响应的一方无法悄悄省略它。
- Ingress 响应**不带** `rollout` 块（没有副本可滚），只回读已保存的路由与 TLS 引用。

## KubernetesWriteConflict

**KubernetesWriteConflict** 是并发冲突：调用方提交时携带的 `resource_version` 已不再匹配对象当前版本，本次写入被**拒绝**而不是应用。

要点：

- 决策：控制台与 MCP 的**全部**写操作**必填** `resource_version`（先读后改，防盲改覆盖）。
- 两条到达路径：本地比对发现版本过期（`InvalidArgument`，文案含 `resource_version`），或读到与写入之间他人提交导致 API Server 返回 `409`（`Aborted`）。
- 两者都**不覆盖**远端对象、**不自动重试**。控制台把它映射为 409 并只提供「重新加载最新状态」，不提供重试按钮。
- 高并发场景下操作者需手动重读重试，这是刻意的取舍。

## ServerOperation

**ServerOperation** 是 Server 操作历史中的一条只读记录，由换 IP、SSH 或证书模块的已有记录映射而来。它不单独存储，也不能用来执行或重试操作。

- 以 `(source, operation_id)` 标识；`operation_id` 只在同一来源内唯一。
- `outcome` 是跨模块的统一状态，仅供筛选和展示；`raw_status` 是模块自己的状态，以它为准。

## CloudSigmaChange

**CloudSigmaChange** 是一次 CloudSigma 实例的受控换 IP：从人工授权、停机、可选的网卡修改、开机到逐项验证的完整记录，存于 `cloudsigma_changes`。

要点：

- 与 **IPRotationOperation** 无关：后者是一次 HTTP POST，前者是带停机的多步流程。一台 Server 只能启用其中一种。
- `phase` 是走到哪一步，`status` 是整体状态，二者正交：`needs_attention` 时仍停在某个 `phase` 并继续观察。
- 地址结果（`address_outcome`）与业务检查分开判断：地址变了不代表业务恢复，地址没变也不代表业务恢复。
- 占用的单位是**实例**（区域 + UUID），不是 Server。
- **维护窗口**（`authorized_until`）限制关机和修改地址，不限制开机。

## 相关架构决策

见 [docs/adr/](./docs/adr/)：

- [ADR-0001：MongoDB 明文存储证书与 DNS Secret](./docs/adr/0001-plaintext-secrets-in-mongodb.md)
- [ADR-0002：active/previous 单文档双版本模型](./docs/adr/0002-active-previous-single-document.md)
- [ADR-0003：独立 Server 分发 Token](./docs/adr/0003-server-certificate-distribution-token.md)
- [ADR-0004：独立 Certificate Reconciler](./docs/adr/0004-certificate-reconciler.md)
- [ADR-0005：IP 轮换的单槽位互斥与不明结果](./docs/adr/0005-ip-rotation-single-slot-and-unknown-outcome.md)
- [ADR-0006：IP 轮换配置不在 MongoDB 中保存授权材料](./docs/adr/0006-ip-rotation-no-authorization-in-mongodb.md)
- [ADR-0007：IP 轮换的至多一次执行与预检确认](./docs/adr/0007-ip-rotation-at-most-once-execution.md)
- [ADR-0008：Kubernetes 凭据只在部署环境按集群隔离](./docs/adr/0008-kubernetes-credentials-deployment-only.md) — **已被 ADR-0010 替代**；「按集群隔离、无隐式回退」要求仍然有效
- [ADR-0009：IP 轮换自动化的解耦消费、授权与审批分离、发前重查与 MCP 零绕过](./docs/adr/0009-ip-rotation-automation-policy.md)
- [ADR-0010：Kubernetes 集群连接改由 Web 控制台管理并存于 MongoDB](./docs/adr/0010-kubernetes-clusters-console-mongodb.md)
- [ADR-0011：CloudSigma 换 IP 逐步落库，恢复开机优先于变更](./docs/adr/0011-cloudsigma-change-step-by-step.md)
- [ADR-0012：容器内执行命令使用独立的 exec 权限](./docs/adr/0012-kubernetes-pod-exec.md)
- [ADR-0013：受控 Job 使用逐个授予的模板，并以确定的名称保证幂等](./docs/adr/0013-kubernetes-job-templates.md)
- [ADR-0014：按天归档到 S3，核对之后才清理](./docs/adr/0014-archive-before-purge.md)
