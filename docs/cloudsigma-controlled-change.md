# CloudSigma 受控换 IP 与恢复

本文说明如何为一台 CloudSigma Clark 实例更换公网 IPv4，以及出问题时如何恢复。只读预检见 [CloudSigma Clark 只读接入与 PH1 预检](./cloudsigma-readonly-preflight.md)，设计理由见 [ADR-0011](./adr/0011-cloudsigma-change-step-by-step.md)。

它和 [HTTP 换 IP](./server-ip-rotation.md) 是两套流程。HTTP 换 IP 是一次请求；CloudSigma 换 IP 要先停机，再开机，中间任何一步都可能停住，所以按步骤执行、逐步落库。

> **尚未对真实 Clark 验证。** 全部测试使用按官方文档实现的本地模拟器。首次用于真实实例前，先完成[上线前核实](#上线前核实)。

## 能做什么，不能做什么

| 方式 | 过程 | 结果 |
| --- | --- | --- |
| 重启并重新分配动态地址（`renew_dynamic`） | 正常关机 → 开机 → 验证 | 地址由 CloudSigma 在开机时分配，**可能还是原来的地址** |
| 切换到已持有的静态地址（`switch_static`） | 正常关机 → 修改网卡 → 回读确认 → 开机 → 验证 | 只能用账号已订阅且空闲的地址 |

- **不强制断电**：代码里没有 `do=stop`。系统不响应关机时，由人决定怎么办。
- **不花钱**：不能购买或续订地址，写请求白名单中没有订阅端点。
- **不自动触发**：只有管理员能在页面或 Admin API 发起。没有 MCP 工具，也不接告警策略。
- **不重复**：地址没变时不会再试一次。

## CloudSigma 的行为依据

以下来自 CloudSigma 官方文档，流程按它们设计：

| 行为 | 对流程的影响 |
| --- | --- |
| [`dhcp` 地址在开机时分配，每次重启“可能”不同](https://docs.cloudsigma.com/en/latest/network_interfaces.html) | 地址不变是正常结果，不算失败 |
| [`static` 只能用账号拥有的地址](https://docs.cloudsigma.com/en/latest/network_interfaces.html)，且[未绑定实例](https://docs.cloudsigma.com/en/latest/networking.html) | 目标地址必须订阅有效且空闲 |
| [开机、关机返回 202，异步执行](https://docs.cloudsigma.com/en/latest/servers.html) | “已受理”不等于完成，要读实例状态 |
| [正常关机持续发送 60 秒 ACPI 信号，超时后状态退回 `running`](https://docs.cloudsigma.com/en/latest/servers.html) | 等待 5 分钟，因为系统可能在信号结束后才关机 |
| [`stop` 等同于拔掉电源](https://docs.cloudsigma.com/en/latest/servers.html) | 不使用 |
| [实例运行时修改网卡会被忽略](https://docs.cloudsigma.com/en/latest/servers.html) | 只在停机后修改，并回读确认，不相信 200 |
| [网卡列表里缺少的网卡会被删除](https://docs.cloudsigma.com/en/latest/network_interfaces.html) | 发送完整的实例定义，只改公网网卡的地址 |
| [临时盘在停机后丢失数据](https://docs.cloudsigma.com/en/latest/ephemeral_drives.html) | 有临时盘或无法排除时，禁止发起 |

## 启用

默认关闭。在 [CloudSigma 绑定文件](./cloudsigma-readonly-preflight.md#5-受控本地实例绑定配置)中，为单台实例增加 `change` 后重启服务：

```yaml
bindings:
  - server_id: "srv-example-01"
    region: "crk"
    instance_uuid: "4e31777b-92b5-4633-9f31-c28443a63cfd"
    credential_ref: "clark-prod"
    enabled: true
    change:
      enabled: true
      ddns_hostname: "ph1.example.com"
      tls_endpoint: "ph1.example.com:443"
      verify_https_url: "https://ph1.example.com/healthz"
```

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `change.enabled` | `false` | 允许对该实例关机和修改网卡。未启用时仍可预检 |
| `change.ddns_hostname` | 空 | 换后必须解析到新地址 |
| `change.tls_endpoint` | 空 | `域名[:端口]`，端口默认 443。**直接连接实例的新地址**，验证证书与域名匹配。实例前面有 CDN 且不接受直连时留空 |
| `change.verify_https_url` | 空 | 业务地址，必须返回 2xx，不跟随重定向。不能带账号、query 或 fragment；页面和 API 只返回主机名 |

三项验证都建议配置。**一项都不配时，结果只能说明地址是否变化**，页面会标明“业务未验证”。

如果绑定里填了 `expected_public_ipv4`，换 IP 后要改成新地址或删除，否则之后的预检会报 `identity_mismatch`。

CloudSigma 账号的凭据从只读变为可以关机、开机和修改实例。如果当前用的是只读权限的账号，需要更换凭据。

## 发起

在 Server 详情页的「IP Rotation」页签：

1. 选择方式，点「预检」。预检只读取，不满足条件时只列出原因，不出现提交按钮。
2. 逐项确认四件事：停机、费用、能否换回原地址、现在能登录 CloudSigma 控制台。缺一项都不能提交。
3. 设定维护窗口（5–240 分钟，默认 30，从提交时算起）。
4. 提交。服务端会重新检查所有条件，关机前再检查一次。

停机期间该 Server 的监控会照常告警。

维护窗口只限制**关机和修改地址**。窗口到期时如果实例已经停机，会跳过修改地址，仍然开机。

### 不能发起的原因

| 代码 | 含义 |
| --- | --- |
| `change_disabled` | 绑定文件没有启用 `change.enabled` |
| `operation_in_flight` | 该实例有未结束的换 IP |
| `http_rotation_configured` | 该 Server 启用了 HTTP 换 IP，或有未结束的 HTTP 换 IP。两条路径只能留一条 |
| `instance_not_running` | 实例不在运行 |
| `preflight_blocked` | 只读预检未通过，`preflight_reasons` 列出[具体原因](./cloudsigma-readonly-preflight.md#42-d4-结论口径) |
| `address_not_dynamic` | 当前是静态或手动地址，重启不会更换 |
| `target_address_missing` / `target_address_not_applicable` | 切换静态地址时必须填写目标；动态重新分配时不能填写 |
| `target_address_is_current` / `target_address_not_owned` / `target_address_in_use` | 目标就是当前地址；未持有或订阅失效；已绑定到实例 |
| `nic_layout_unsupported` | 切换静态地址要求实例恰好有一张公网网卡 |
| `upstream_unreadable` | 读不到 CloudSigma，或前后读到的地址不一致 |
| `preconditions_changed` | 提交时的地址与预检时不同 |

只读预检会把静态地址判为不可换（`static_assignment`）。切换静态地址时，这一条是唯一允许存在的阻断原因，其他任何原因仍然禁止发起。

## 执行过程

```text
停机前复核 → 正常关机 → 等待停机 →（修改网卡 → 回读确认）→ 开机 → 等待运行 → 逐项验证
```

每个写请求在发送前先落库为 `dispatching`，只有抢到这次更新的进程才能发送：

| 请求状态 | 含义 | 之后 |
| --- | --- | --- |
| `accepted` | CloudSigma 已受理 | 读取实例状态，等待生效 |
| `unknown` | 超时、断线、5xx，或进程在记录结果前退出 | **不重发**，读取实例状态判断 |
| `rejected` | 4xx，没有生效 | 关机被拒则中止；改网卡被拒则按原地址开机；**开机被拒会每 30 秒再试**，因为被拒的请求没有任何效果 |
| `not_sent` | 没有建立连接，请求没有发出 | 关机则中止；改网卡在 1 分钟内重试，仍不行则按原地址开机；开机会一直重试 |
| `skipped` | 不再需要，例如窗口已过、目标地址被占用、实例已在运行 | 继续下一步 |

维护窗口在请求发出前的最后一刻再检查一次。改网卡用的实例定义也在此时读取，如果网卡或磁盘和发起时不同就不发送。CloudSigma 不支持带条件的修改，所以**换 IP 进行中不要在控制台改动这台实例**。

固定时限：等待关机 5 分钟，确认地址设置 1 分钟，等待开机 5 分钟，逐项验证 10 分钟（每 10 秒一次）。

### 逐项验证

四项分别记录，互不替代：

| 检查 | 通过条件 |
| --- | --- |
| 公网 IP（`address`） | CloudSigma 显示实例运行在预期的新地址上 |
| DDNS（`ddns`） | 域名解析到新地址，且不再解析到旧地址 |
| 实例证书（`tls`） | 直连实例的新地址，证书有效且匹配域名 |
| 业务 HTTPS（`service`） | 通过域名访问返回 2xx。DDNS 未通过时不计为通过，避免访问到旧地址上的其他机器 |

### 结果

| 状态 | 含义 |
| --- | --- |
| `succeeded` | 地址按预期更换，已配置的检查全部通过 |
| `unchanged` | 实例恢复运行，地址没变，已配置的检查全部通过 |
| `service_unrecovered` | 实例已开机，但有检查在时限内没通过，或地址不是预期的那个 |
| `aborted` | 在关机生效前结束，实例没有被改动 |
| `needs_attention` | 需要人处理，仍占用该实例，并每 30 秒读取一次状态 |
| `closed` | 由人结束。`code` 保留当时需要处理的原因 |

### 能不能换回原地址

流程走完时会重新核实一次账号对原地址的控制权（由人提前结束的操作不核实，也不显示结论）。只有原地址是静态地址、订阅有效且空闲，才显示“可以换回”，方法是再发起一次「切换到已持有的静态地址」。动态地址在停机后即归还，不能换回。读不到控制权时显示“不能保证”，不会显示为可以换回。

这个结论只代表核实的那一刻，之后订阅仍可能到期。

## 故障处理

| 原因代码 | 实例状态 | 处理 |
| --- | --- | --- |
| `shutdown_timeout` | 运行中 | 系统没有响应关机。可以登录系统或在 CloudSigma 控制台关机，**停机后流程会自动继续并开机**；不想继续就先「结束这次操作」 |
| `start_rejected` | 停机 | 连续 5 分钟被拒。到控制台查看原因（例如余额或资源不足），解决后会自动开机，也可以直接在控制台开机 |
| `start_unconfirmed` | 停机或启动中 | 开机请求可能没送达。确认仍是停机后点「再启动一次」 |
| `stopped_after_start` | 停机 | 开机成功后又停了。可能是系统启动失败，也可能是有人关的，所以不自动开机。查明后点「再启动一次」 |
| `start_not_sent` | 停机 | 连不上 CloudSigma 或凭据不可用。会一直重试，也可以在控制台开机 |
| `definition_changed` | 停机 | 网卡或磁盘和发起时不同，为避免损坏数据没有自动开机。核对配置后点「再启动一次」，即接受当前配置；如果点的时候又变了，会要求重新核对 |
| `address_unreadable` | 运行中 | 在运行但读不到公网地址，到控制台查看网卡。能读到后自动继续 |
| `upstream_unreadable` | 未知 | 读不到 CloudSigma，恢复后自动继续 |
| `binding_changed` | 未知 | 绑定文件中的实例被删除、停用或改动。操作仍显示在页面上；恢复绑定并重启服务后自动继续，或到控制台处理后「结束这次操作」 |

在 CloudSigma 控制台手动开机后，流程会自动识别并继续验证，不需要在 FishOps 里再操作。

「结束这次操作」不会改动实例。如果当时实例停机，之后要自己开机；如果系统还在缓慢关机，也不会再自动开机。

## 停用与回滚

- **立即停止新的变更**：把 `change.enabled` 改为 `false` 并重启。进行中的操作不会再关机或改地址，但已经停机的实例仍会开机。
- **不要在操作进行中删除绑定**：FishOps 会失去开机的能力。先确认没有 `running` 或 `needs_attention` 的操作。
- **代码回滚**：确认没有进行中的操作后 revert 本功能的合并提交。没有改动任何现有集合；`cloudsigma_changes` 可以保留，旧版本不会读取。
- **发布**：退出时会等待正在发送的请求记录结果，最长约 75 秒。Kubernetes 的 `terminationGracePeriodSeconds` 建议不小于 120；被提前终止时，该请求按 `unknown` 处理，不会重发。

## 上线前核实

代码无法判断、需要人在真实环境确认的事项：

- [ ] **费用**：停机再开机是否影响计费或突发资源价格。静态地址的订阅费用和到期日。
- [ ] **动态地址是否真的会变**：官方只说“可能”。如果 Clark 大多分配原地址，应改用静态切换。
- [ ] **正常关机**：在系统内确认会响应 ACPI 关机（例如 Linux 的 `systemd-logind`），并确认开机后业务能自动启动。
- [ ] **带外访问**：能登录 CloudSigma 控制台，并能打开 VNC 或串口。
- [ ] **修改网卡的请求**：流程会把读到的完整定义原样发回，只改地址。文档示例支持这种写法，但没有在 Clark 上试过。建议先用一台可丢弃的实例完整走一遍静态切换。
- [ ] **维护窗口**：选业务可以中断的时间，按 30 分钟以上预留。

## 接口与数据

`neoline.v1.CloudSigmaChangeService`，全部方法仅限 `admin`：

| RPC | 说明 |
| --- | --- |
| `GetCloudSigmaChangeSettings` | 是否绑定、是否启用、配置了哪些验证 |
| `PreflightCloudSigmaChange` | 只读检查，返回原因、当前与目标地址、能否换回 |
| `SubmitCloudSigmaChange` | 提交。需要 `expected_current_ip`、`idempotency_key`（重复提交返回同一操作）和全部确认项 |
| `GetCloudSigmaChange` / `ListCloudSigmaChanges` | 查询 |
| `RecoverCloudSigmaChange` | 对 `needs_attention` 的操作再启动一次，或结束它 |

审计的 `resource_type` 为 `cloudsigma_change`：预检记为 `preflight`，提交和恢复记为 `execute`，并带上操作 ID。

操作保存在 MongoDB `cloudsigma_changes`，以 `majority` 写入（防止主节点切换时丢失“已发送”标记），不设过期时间，不含凭据、实例定义或上游响应：

| 索引 | 作用 |
| --- | --- |
| `uniq_id` | 操作 ID 唯一 |
| `uniq_server_idempotency_key` | 同一 Server 的幂等键唯一 |
| `uniq_inflight_per_instance` | 每个实例（区域 + UUID）最多一个未结束的操作，两个 Server 绑定同一实例时也成立 |
| `server_created_desc` | 历史列表 |
| `due` | 后台领取到期的操作 |

已知限制：

- Server 详情页的「操作历史」尚未包含 CloudSigma 换 IP，记录在「IP Rotation」页签内查看。
- 换 IP 进行中时，如果有人为同一台 Server 启用 HTTP 换 IP，HTTP 一侧不会拒绝。

## 测试

```bash
go test -race ./internal/cloudsigma/... ./internal/connectapi ./internal/iprotation/executor

# 需要一次性 MongoDB；未设置时跳过
FISHOPS_TEST_MONGO_URI=mongodb://127.0.0.1:27017 go test -race ./internal/store -run CloudSigma
```

`internal/cloudsigma/cloudsigmatest.Simulator` 按上面的官方行为模拟一台实例，可以注入拒绝、超时、断线、系统不关机、延迟关机、开机失败等故障。测试覆盖每一步之后的进程重启、发送前后的崩溃、多副本并发，以及不发送 `do=stop` 和订阅请求。
