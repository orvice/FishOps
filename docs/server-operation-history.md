# Server 操作历史（只读）

在一条时间线上查看某台 Server 的换 IP、SSH 和证书操作。它只读取各模块已有的记录，不新建操作集合，也不提供执行、重试或核查入口。

- 接口：`OperationHistoryService.ListServerOperations`
- 界面：Server 详情页「操作历史」页签
- MCP：没有对应工具

## 数据来源

| 来源 | 事实源 | 归属 Server 的依据 | 保留时间 |
| --- | --- | --- | --- |
| 换 IP | `ip_rotation_operations` | `server_id` | 长期 |
| SSH | `audit_logs`（`resource_type=ssh`） | `resource_id` | 长期；启用[数据清理](./features.md#s3-归档与数据清理)后为 `archive.audit_logs.retention_days` |
| 证书 | `certificate_operations` | 创建时记录的 `server_ids`；旧记录按证书当前绑定推算 | 删除证书时一并删除 |

SSH 以审计日志为准，因为异步任务只存在 Redis 中，结束 24 小时后清除，而且不记录操作者。

以下内容不会出现在时间线上：

- SSH 连接测试、任务查询和取消调用本身。
- 控制台发起、但在执行前就被拒绝的 SSH 调用，例如参数错误、无权限或未启用 SSH。
- 正在执行的同步 SSH 命令，它在返回后才写入审计日志。
- 未绑定任何 Server 的证书操作。

## 字段

| 字段 | 说明 |
| --- | --- |
| `source` / `operation_id` | 来源与操作 ID。ID 只在同一来源内唯一。同步 SSH 命令使用审计记录 ID，异步任务使用 `job_id` |
| `type` | `rotate`；`exec`、`exec_async`；`issue`、`renew`、`revoke` |
| `outcome` | 统一状态，见下表 |
| `raw_status` | 模块自己的状态，始终以它为准；空表示未记录 |
| `actor` | 账号邮箱、MCP token 前缀或策略名；空表示未记录 |
| `entrypoint` | `api`、`mcp`、`policy`、`system`；空表示未记录 |
| `trigger` | 手动、自动、审批后执行；未指定表示未记录 |
| `summary` | 模块的脱敏摘要，返回前再次脱敏 |
| `started_at` / `finished_at` | 开始与结束时间；`finished_at` 为空表示进行中或未记录 |
| `exit_code` | 仅 SSH，命令执行完才有 |
| `previous_ip` / `result_ip` | 仅换 IP |
| `managed_certificate_id` / `primary_domain` | 仅证书 |
| `server_inferred` | 为 `true` 表示证书旧记录，按当前绑定推算 |

响应不包含 SSH 命令、输出或错误原文，也不包含供应商端点、凭据、幂等键、DNS 挑战记录和证书内容。SSH 命令可能带有密码，需要时由 admin 到审计日志查询。

### 统一状态

| `outcome` | 换 IP | SSH | 证书 |
| --- | --- | --- | --- |
| 进行中 | `accepted` | `running` | `Pending`、`Running` |
| 成功 | `changed` | `succeeded` | `Succeeded` |
| 失败 | `failed`、`unchanged` | `failed`、`timed_out`、调用失败 | `Failed` |
| 已取消 | — | `canceled` | — |
| 需人工处理 | `outcome_unknown`、`service_unrecovered`、`recovery_failed` | — | — |
| 结果未知 | 无法识别的状态 | `lost`、未记录结果 | 无法识别的状态 |

`unchanged` 归为失败，因为供应商确认地址没有变，换 IP 的目的没有达到。

## 权限

先按角色确定可见来源，再查询和分页；不可见的来源不会被读取。

| 角色 | 换 IP | SSH | 证书 |
| --- | --- | --- | --- |
| `admin` | 可见 | 可见 | 可见 |
| `ip_rotation_viewer` / `_configurator` / `_operator` | 可见 | — | — |
| 其他角色 | `permission_denied` | | |

- 不指定 `sources` 时返回全部可见来源，`available_sources` 列出它们。
- 指定了不可见的来源时返回 `permission_denied`，不会静默忽略。
- 每次查询写一条审计记录，`resource_type` 为 `operation_history`。

## 筛选与分页

- `sources`、`outcomes` 可多选。`start_time` 包含边界，`end_time` 不包含，都作用于 `started_at`。
- `page_size` 默认 50，最大 200。
- 按开始时间从新到旧排列；同一时刻依次按来源（换 IP、SSH、证书）和 ID 倒序。`page_token` 记录最后一条的位置，因此翻页期间新增记录不会造成重复或遗漏。
- 更换 Server 或筛选条件后必须从第一页开始。
- `outcome` 在读取后计算。按状态筛选时单次请求最多检查 1000 条，可能返回不足一页甚至空页；只要 `next_page_token` 不为空就可以继续翻页。

## 新增的记录

为了补全历史，以下写入点增加了字段。只影响新记录，旧记录显示「未记录」。

| 位置 | 新增 |
| --- | --- |
| `audit_logs`：同步 SSH（控制台与 MCP `ssh_exec`） | `metadata.ssh_status`、`metadata.exit_code` |
| `audit_logs`：MCP `ssh_exec_start` | `metadata.job_id` |
| `audit_logs`：异步任务结束时新增一行 | `source=system`、`action=ssh_job_finished`、`resource_id=<job_id>`，`metadata` 含 `server_id`、`ssh_status`、`exit_code` |
| `certificate_operations` | `actor`、`source`、`trigger`、`server_ids`（创建时绑定的 Server，未绑定为空数组） |

任务结束记录由使任务进入终态的副本写入，每个任务一条，不含命令与输出。写入失败只记日志，不影响任务；此时 24 小时内仍可从 Redis 读到结果，之后显示「结果未知」。

索引在启动后于后台创建，不阻塞启动：

- `audit_logs`：`by_resource_occurred_at`（`resource_type`、`resource_id`、`occurred_at` 倒序、`id` 倒序）
- `certificate_operations`：`server_created`（`server_ids`、`created_at` 倒序）

创建期间时间线可用但较慢，创建期限 30 分钟。失败只记录警告日志，下次启动时重试；完成时日志为 `operation history indexes ready`。

## 故障表现

| 情况 | 表现 |
| --- | --- |
| MongoDB 不可用 | 请求失败，不返回部分结果 |
| Redis 不可用 | 时间线正常返回，尚未写入结束记录的任务显示「结果未知」 |
| 运行任务的副本异常退出 | 任务在下次被查询或该 Server 启动新任务时标记为 `lost` |

## 回滚

直接回退到旧版本即可，不需要迁移数据。旧版本会忽略新增字段；新增的 `ssh_job_finished` 记录会出现在审计页。

回退期间旧版本写入的证书操作没有 `server_ids`，再次升级后按当前绑定推算。如需清理索引：

```javascript
db.audit_logs.dropIndex("by_resource_occurred_at")
db.certificate_operations.dropIndex("server_created")
```

## 测试

```bash
go test ./internal/ophistory ./internal/connectapi
FISHOPS_TEST_MONGO_URI=mongodb://127.0.0.1:27017 go test ./internal/store -run OperationHistory
```

第二条命令用真实 MongoDB 验证分页、SSH 记录筛选、任务过期后的结果和证书归属；未设置变量时跳过，CI 目前不运行。
