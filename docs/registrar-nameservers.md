# 注册商 — 域名 Nameserver 委派管理

本文档说明 FishOps 如何在 **注册商侧** 管理域名的 Nameserver 委派。首版仅支持 Porkbun。

## 范围

本功能只做一件事：读取某个域名在注册局/注册商处的 Nameserver 集合，并在人工确认差异后替换它。

**明确不做**：

- A、AAAA、CNAME、MX、TXT、SRV、CAA 等任何解析记录的新增、修改、删除。
- 域名注册、续费、转移、联系人、DNSSEC、URL Forwarding、Glue 记录。
- 自动或定时修改 Nameserver；本功能只有人工触发的写入路径。
- 把 Nameserver 变更与 Monitor、ManagedCertificate 联动。

## 数据模型

### RegistrarAccount

可复用的注册商 API 凭据。Admin 通过 `RegistrarService` 或控制台「注册商」页管理。

MongoDB collection：`registrar_accounts`

```yaml
id: reg_<uuid>                    # 资源 ID，唯一索引
name: prod-porkbun                # 显示名称，全局唯一
provider: porkbun                 # 首版固定 porkbun
account_label: fishops            # Porkbun /ping 返回的账户名，用于辨认 Key 归属
scopes: [read, domains]           # /ping 返回的 Key 权限；为空表示全权限 Key
api_key: "<secret>"               # Porkbun API Key 明文；永不出现在响应、日志或审计
secret_api_key: "<secret>"        # Porkbun Secret API Key 明文；同上
nameserver_management_ready: true # 保存时是否具备 read + domains
credentials_verified_at: 2026-12-28T06:00:00Z
created_at: ...
updated_at: ...
```

索引：

- `id`：唯一
- `name`：唯一
- `created_at`：列表排序（降序）

Secret 处理沿用 [ADR-0001](./adr/0001-plaintext-secrets-in-mongodb.md)：明文存 MongoDB，读取接口只返回
`api_key_configured` / `secret_api_key_configured` 布尔值；更新时留空表示保留已存值。

### RegistrarNameserverConfirmation

一次「已评审待提交」的变更计划。这是本功能唯一的写入授权载体。

MongoDB collection：`registrar_nameserver_confirmations`

```yaml
id: rns_<uuid>                    # 确认 ID，唯一索引
registrar_account_id: reg_...
domain: example.com               # 已规范化的域名
previous_nameservers: [...]       # 准备时读到的集合
desired_nameservers: [...]        # 已排序去重的目标集合
no_change: false                  # 目标是否已等于当前
confirmed_by: admin@example.com   # 准备该计划的会话邮箱
created_at: ...
expires_at: ...                   # 15 分钟后过期（TTL 索引自动清理）
consumed_at: null                 # 提交后写入；第二次提交被拒绝
cancelled_at: null                # 取消后写入；取消不联系注册商
```

索引：

- `id`：唯一
- `expires_at`：TTL 索引（`expireAfterSeconds: 0`），过期计划不可重放

**为什么存两份集合**：提交时使用计划里记录的 `desired_nameservers`，而不是请求体里的值。
因此提交阶段无法替换成另一个集合，被评审的差异与实际写入的差异一定是同一份。

## Porkbun API 契约

Base URL：`https://api.porkbun.com/api/json/v3`。凭据通过 **请求头** 传递
（`X-API-Key` / `X-Secret-API-Key`），不放在 JSON body 中。

| 用途 | 端点 | 需要的权限 |
| --- | --- | --- |
| 校验凭据 | `POST /ping` | `read` |
| 列出账户域名 | `POST /domain/listAll` | `read` |
| 读取 Nameserver | `POST /domain/getNs/{domain}` | `read` |
| 修改 Nameserver | `POST /domain/updateNs/{domain}` | `domains` |

要点：

- `/ping` 返回 `account` 与 `scopes`。`scopes` 为空表示这是全权限 Key（旧 Key 没有 scope 限制）。
  只要 `read` 与 `domains` 都在，账户即标记为 `nameserver_management_ready`。
- `listAll` 每页最多 1000 个域名，用 `start` 偏移翻页；客户端会一直翻到不足一页为止（最多 20 页）。
- **Nameserver 是无序集合**。注册局可以按任意顺序返回，所以比较一律按集合处理；如果按列表比较，
  每次读取都会显示「差异」，形成永久性的假漂移。
- `updateNs` 成功只代表注册商受理。若域名当前委派到其他 Nameserver 服务商，Porkbun 仍会返回
  `SUCCESS` 并附带 `warnings`（说明这次修改只写入 Porkbun 自己的 zone，不影响实际解析）。这些
  `warnings` 原样透传给操作者。
- 错误码用于分类，不用于展示。`INVALID_API_KEYS_*` / `MISSING_SECRETAPIKEY` 归为凭据无效；
  `IP_NOT_ALLOWED` / `DOMAIN_NOT_ALLOWED` / `INSUFFICIENT_SCOPE` / `API_ACCESS_DISABLED` 归为权限不足；
  `DOMAIN_NOT_FOUND` / `INVALID_DOMAIN` 归为不存在；`RATE_LIMIT_EXCEEDED` 归为限流。

## 提交前后的核对

写入是「准备 → 确认 → 提交 → 回读」四步，任何一步都不跳过：

1. **准备**（`PrepareRegistrarNameserverChange`）：校验输入 → 读取当前集合 → 计算 added/removed →
   保存计划。**不写注册商**。
2. **确认**：控制台弹窗展示域名、当前集合、目标集合与逐条 added/removed 差异。取消则调用
   `CancelRegistrarNameserverChange`，计划作废，注册商完全未被访问。
3. **提交**（`ApplyRegistrarNameserverChange`）：原子消费计划（未过期、未取消、未使用、且由同一人准备），
   用计划里的目标集合调用 `updateNs`。
4. **回读**：无论提交结果如何，都重新调用 `getNs` 核对。

回读结果映射为六种明确结论，`verified` 仅在 `APPLIED` 时为 true：

| Outcome | 含义 | 操作者下一步 |
| --- | --- | --- |
| `APPLIED` | 提交被接受，且回读等于目标 | 完成 |
| `APPLIED_READBACK_MISMATCH` | 提交被接受，但回读与目标不同 | 核对后决定是否重试 |
| `APPLY_FAILED` | 注册商拒绝，集合未变化 | 修正原因后重试（计划已释放） |
| `READBACK_FAILED` | 提交被接受，但回读失败，最终状态未知 | 先重新读取，再决定 |
| `UNCONFIRMED` | 提交报错且回读也失败 | 先重新读取，再决定 |
| `NO_CHANGE` | 目标已等于当前，未提交任何写入 | 完成 |

补充语义：

- 提交报错但回读已等于目标时，结论是 `APPLIED`：写入确实落地了（例如响应超时），以注册局为准。
- 明确的拒绝（凭据、权限、不存在、限流、上游错误、响应无法解析）会释放计划，允许用同一份已评审
  差异重试；网络失败则只有回读确认集合仍是准备时的旧集合，才释放计划。
- 回读失败时**不会**假装成功，也不会把「注册商受理」当作「已生效」。

## 输入校验

域名与 Nameserver 都在服务端校验，客户端的校验只是提前反馈：

- 域名：小写、去尾点、至少两个 label；拒绝 `/`、`\`、`?`、`#`、`@`、`:`、空格、通配符与 IP 字面量。
  域名会被插入注册商 URL 路径，所以这一步同时是路径注入的防线。
- Nameserver：RFC 1035 主机名规则（字母/数字/连字符，label 不以下划线开头，长度受限），
  至少两个 label。
- 集合：去重、排序、小写、去尾点；数量限制 **2–12**。
- 重复项、IP、URL、单 label、超过 12 项都在读取注册商之前被拒绝。

## RPC 契约

Connect 服务：`RegistrarService`（挂载于 `/api/grpc`）。**所有方法要求 admin 角色**。

| RPC | 说明 |
| --- | --- |
| `ListRegistrarAccounts` | 分页列出账户；不含凭据 |
| `CreateRegistrarAccount` | 请求体必须同时给 `api_key` 与 `secret_api_key`；先校验后保存 |
| `GetRegistrarAccount` | 按 ID 查询；不含凭据 |
| `UpdateRegistrarAccount` | 改名不需要校验；任一半凭据非空时，用「新的一半 + 已存的另一半」组合校验 |
| `DeleteRegistrarAccount` | 只删 FishOps 记录，不触碰注册商 |
| `ListRegistrarDomains` | 账户域名列表，支持 `search` 子串过滤与偏移分页 |
| `GetRegistrarDomainNameservers` | 实时读取一个域名的 Nameserver 与注册商 advisory |
| `PrepareRegistrarNameserverChange` | 返回计划与差异；不写入 |
| `CancelRegistrarNameserverChange` | 作废计划；不联系注册商 |
| `ApplyRegistrarNameserverChange` | 消费计划、写入、回读核对 |

错误映射（Connect code）：

| 情况 | Code |
| --- | --- |
| 名称重复 | `AlreadyExists` |
| 输入非法 / 缺账户 ID / 缺凭据 | `InvalidArgument` |
| 计划过期、已用、已取消或由他人准备 | `FailedPrecondition` |
| 注册商拒绝凭据 | `Unauthenticated` |
| 权限不足（scope / IP / 域名白名单 / 未开启 API Access） | `PermissionDenied` |
| 域名不在账户下 | `NotFound` |
| 网络失败、限流、响应无法解析 | `Unavailable` |
| 未装配 registrar 管理器 | `FailedPrecondition` |

注册商返回的原始 message 一律丢弃：它可能带请求 ID 或账户状态。响应只包含固定句式 +
`RegistrarFailureKind` 分类。

## 审计

审计资源类型：`registrar`。

| 动作 | 触发 | 记录内容 |
| --- | --- | --- |
| `read` | 列表、读取 Nameserver | 账户 ID（metadata 含域名） |
| `create` / `update` / `delete` | 账户增删改 | 账户 ID；凭据变更只记 `credentials_rotated=true` |
| `preflight` | 准备变更 | 账户 ID，metadata 含 `domain`、`nameservers_added`、`nameservers_removed`、`no_change` |
| `execute` | 提交变更 | 计划 ID，metadata 含 `domain`、`outcome`、`verified` |
| `cancel` | 取消计划 | 计划 ID，metadata 含 `cancelled` |

审计行、结构化日志与 API 响应都不包含 API Key、Secret、注册商原始 message。

## 控制台

导航「安全与集成 → 注册商」。

`/registrar`（账户）：

- 列出账户、注册商、`/ping` 返回的账户名、权限是否满足、凭据是否完整、最近校验时间。
- 新增账户（Key 保存前校验）、改名、轮换凭据、删除。
- 权限不足时标红并提示补充 `read` / `domains`。

`/registrar/domains`（域名与 Nameserver）：

- 顶部切换账户；左侧域名列表（到期时间、API Access 开关），支持搜索。
- 右侧读取当前 Nameserver，可增删改列表项；本地即时校验。
- 「准备变更」打开确认弹窗：展示域名、当前集合、目标集合、逐条新增/移除、风险提示与过期时间。
- 「取消，不写入」关闭弹窗并作废计划。
- 提交后展示六种结论之一、回读集合、分类原因与对应建议，并自动重新读取当前值。
- 域名未开启 API Access 时禁止提交并说明原因。

## 运维

- 无需新增部署配置：凭据存 MongoDB，功能随服务启动即装配。
- 出站访问需可达 `https://api.porkbun.com`（HTTPS，TLS 1.2+）。客户端不跟随重定向、不走代理，
  避免凭据被转发到其他主机。
- 删除账户只影响 FishOps 记录；Porkbun 侧 Key 需在 Porkbun 控制台吊销。
- 确认计划 15 分钟过期；过期后需重新准备，避免用陈旧差异写入。

## 测试

`internal/registrar` 与 `internal/connectapi` 的测试全部使用 **模拟 Porkbun API**（`httptest` 服务），
覆盖：

- 凭据校验成功/失败、失败不落库、权限不足告警；
- 轮换失败保留旧凭据、仅改名不触发校验；
- 域名过滤、分页、路径注入拒绝；
- 准备不写入、提交恰好写入一次、回读一致；
- 计划重放、过期、他人准备、取消后提交均被拒绝；
- 回读不一致、回读失败、提交报错但实际落地、权限拒绝后重试；
- 凭据不出现在响应、错误、审计与结果结构中。

没有测试接触真实 Porkbun 账户，也没有任何测试会修改真实域名。

## 相关文档

- [证书管理 — DNS 账户](./certificate-management-dns-accounts.md)：DNS-01 侧（Cloudflare）的凭据模型，与本功能的注册商侧凭据相互独立
- [ADR-0001：MongoDB 明文存储 Secret](./adr/0001-plaintext-secrets-in-mongodb.md)
- [领域术语](../CONTEXT.md)：`RegistrarAccount`、`RegistrarNameserverChange`
