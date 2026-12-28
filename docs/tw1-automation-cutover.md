# TW1 换 IP 自动化：从 `air/auto` 切换到 FishOps

本文是 `FISHOPS-7` 的切换手册，只针对 TW1。

**当前状态：只做过演练。** 没有停用或启用任何任务，没有连接生产 Grafana，也没有调用真实供应商。编写时没有读过 `air/auto` 的代码，手册里的触发规则来自规格。实际停启、权限转移和生产切换需要单独批准。

## 先看这三点

1. **必须先停旧任务，再启用 FishOps。** FishOps 的互斥只管得住自己发起的操作，看不到外部任务。顺序反了，一次告警会换两次 IP，演练已复现。
2. **旧任务停止后，要重新确认 TW1 的当前 IP。** FishOps 换 IP 前只核对自己记录的地址，不会去查实际地址。旧任务在此期间换过 IP，FishOps 并不知道。
3. **FishOps 不更新 DNS。** 它只查询域名是否已指向新地址。如果现在由 `air/auto` 更新 DDNS，停掉它之前必须先安排别的更新方式。

## 切换前必须核对

以下信息只能从旧任务和生产环境得到。**任何一项没有答案，都不要进入第 2 步。**

| # | 要核对的内容 | 为什么重要 | 结果 |
| --- | --- | --- | --- |
| 1 | 触发条件：指标、网卡、阈值、平均窗口、持续时间 | 下文规则取自规格：双向 3 分钟平均都低于 2 Mbps，持续 5 分钟，且采集正常。不一致时先改规则再对比 | 待填 |
| 2 | 换 IP 后由谁更新 DDNS | FishOps 不更新 DNS | 待填 |
| 3 | 有没有冷却时间或每日上限 | FishOps **没有**。流量恢复后再次变低会再换一次 | 待填 |
| 4 | 换过一次但流量仍低时，会不会再换 | FishOps 在告警恢复前不会再换 | 待填 |
| 5 | 采集中断时怎么处理 | FishOps 一律不换 | 待填 |
| 6 | 上次结果未知的状态存在哪里，怎么判断，由谁解除 | 停用旧任务后要先处理完，见第 3 步 | 待填 |
| 7 | 在哪里运行，怎么停，怎么确认不会被重新拉起（定时任务、第二个副本、GitOps 自动同步、手工脚本） | 决定“已停用”是否可信 | 待填 |
| 8 | 用的端点和凭据；TW1 与 VN1 是不是同一台机器 | 同一台机器的两个入口必须设置相同的 `rotation_group` | 待填 |
| 9 | 还做了哪些事：发通知、重载证书、重启服务等 | 停用后这些动作会一起消失 | 待填 |
| 10 | 最近几次触发的时间和结果 | 第 1 步要用它对比 | 待填 |

## 告警规则

规则和测试在 [`docs/grafana/tw1-low-traffic.rules.yml`](./grafana/tw1-low-traffic.rules.yml) 与 [`tw1-low-traffic.rules.test.yml`](./grafana/tw1-low-traffic.rules.test.yml)。使用前替换实例、网卡和 `server_id`，指标名以实际采集为准。

Grafana 托管规则这样配置：

| 设置 | 值 |
| --- | --- |
| 查询 A | 规则文件中 `record` 的表达式 |
| 条件 | A 大于 0 |
| 评估间隔 / 等待时间 | 1m / 5m |
| No Data | **No Data** |
| Error | **Error** |
| 标签 | `server_id=<TW1 的 Server ID>` |
| 联络点 | FishOps 的 `POST /api/webhooks/grafana`，见[接收说明](./grafana-webhook-receiver.md) |

- 表达式在流量正常时返回 0，断采时才返回空。不要改成 `... < 2e6`：那样流量正常也返回空，Grafana 会一直报无数据，FishOps 会一直拒绝动作。
- No Data 或 Error 即使误设为 Alerting 或 Keep Last State，FishOps 也会按断采处理，不会换 IP。代价是告警触发期间只要断采过一次，数据恢复后本次告警仍按断采处理，待审批的申请也无法批准，直到告警恢复后重新触发。按上表设置可以避免。

## 回放对比

每一行都由演练测试实际跑出。“参考规则”是规格的要求，不是旧任务的实测行为；“待核对”表示规格没有写明。

| 样例 | 参考规则 | FishOps 最后一次决策 | FishOps 换 IP 请求数 |
| --- | --- | --- | --- |
| 流量正常 | 不换 | 无决策 | 0 |
| 双向低流量满 5 分钟 | 换 | `executed / allowed` | 1 |
| 断采，规则进入 No Data | 不换 | 无决策 | 0 |
| 断采，规则把 No Data 当作 Alerting | 不换 | 无决策 | 0 |
| 低流量，同时另一条规则断采 | 不换 | `blocked / alert_not_actionable` | 0 |
| IP 已在外部变化，FishOps 仍记着旧地址 | 不换 | `executed / allowed` | 1 |
| IP 已变化，当前 IP 尚未在 FishOps 确认 | 不换 | `blocked / current_ip_unverified` | 0 |
| FishOps 上次结果未知 | 不换 | `blocked / current_ip_unverified` | 1 |
| 旧任务上次结果未知，未告知 FishOps | 不换 | `executed / allowed` | 1 |
| 启用自动模式时告警早已触发 | 换 | `blocked / policy_missing` | 0 |
| 换过一次后流量仍低，告警未恢复 | 待核对 | `executed / allowed` | 1 |
| 换过后恢复，10 分钟后又低 | 待核对 | `executed / allowed` | 2 |

“FishOps 上次结果未知”中的 1 次是结果未知的那次请求，之后没有再发。

### 差异与处理

| 差异 | 处理 |
| --- | --- |
| 外部换过 IP，FishOps 仍会按旧记录换 | 切换前不在 FishOps 填写当前 IP，未填写时一律拒绝。停用旧任务后再确认（第 3 步） |
| 旧任务的未知结果，FishOps 不知道 | 同上：处理完未知结果，才确认当前 IP |
| 启用时告警已在触发，FishOps 不会补做 | 预期行为。需要立即换时，用页面手动换 IP |
| 没有冷却时间 | 旧任务有冷却时，先用审批模式观察频率，再决定是否启用自动 |

## 切换步骤

任何时刻最多只有一个执行者。每一步都在演练中发送过一次低流量告警，结果如下：

| 步骤 | 旧任务 | FishOps 策略 | FishOps 换 IP 配置 | 告警到来时谁会换 IP |
| --- | --- | --- | --- | --- |
| 0. 准备 | 运行 | 无 | 停用 | 旧任务 |
| 1. 影子对比 | 运行 | `notify_only` | 停用 | 旧任务 |
| 2. 停用旧任务 | **停止** | `notify_only` | 停用 | 没有 |
| 3. 核查未决状态 | 停止 | `notify_only` | 停用 | 没有 |
| 4. 审批模式 | 停止 | `require_approval` | 启用 | FishOps，每次都要人批准 |
| 5. 自动模式 | 停止 | `automatic` + 授权 | 启用 | FishOps |

策略目前没有页面，用下面的命令操作；换 IP 配置和当前 IP 在 Server 详情的「IP Rotation」页签设置。

```bash
BASE=https://fishops.example
TOKEN=...      # admin 会话的 token
SERVER=srv_... # TW1 的 Server ID

api() {
  curl -sS --fail-with-body -X POST "$BASE/api/grpc/neoline.v1.$1" \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d "$2"
}
```

### 0. 准备

1. 填完上面的核对表。
2. 在 FishOps 建好 TW1 的换 IP 配置，**保持停用**，填写 `ddns_hostname` 和 `verify_https_url`。与 VN1 同机时设置相同的 `rotation_group`。
3. **不要**填写当前 IP。
4. 在 Grafana 建好告警规则和联络点。

配置停用期间，自动和手动换 IP 都会被拒绝。

### 1. 影子对比

```bash
api IPRotationPolicyService/UpsertIPRotationPolicy '{"policy":{
  "serverId":"'"$SERVER"'",
  "mode":"IP_ROTATION_POLICY_MODE_NOTIFY_ONLY",
  "match":{"alertNames":["TW1LowTraffic"]}
}}'
```

告警到来后查看决策：

```bash
api IPRotationPolicyService/ListIPRotationPolicyDecisions '{"serverId":"'"$SERVER"'","pageSize":50}'
```

- `CONFIG_NOT_READY`：触发条件成立，只因换 IP 配置停用而没有动作。这就是“FishOps 本来会换”。
- `ALERT_NOT_MATCHED`、`EVENT_STALE`、`ALERT_NOT_ACTIONABLE`：条件不成立。

按时间与旧任务的触发记录逐条对比。**至少覆盖旧任务的一次真实触发，并解释清楚每一处差异，才能进入下一步。** 此阶段不会发送通知，因为决策在通知之前就被拒绝了。

### 2. 停用旧任务

按核对表第 7 项的方法停止，然后确认：

- 没有正在运行的实例，也没有等待执行的任务；
- 不会被 GitOps 或调度器重新拉起；
- 等过一个完整的评估周期（至少 6 分钟），没有新的触发记录。

这一步到第 4 步之间没有任何自动换 IP。请选在能接受手动处理的时间段，并通知值班人员。

### 3. 核查未决状态

1. 按核对表第 6 项查看旧任务最后一次结果。
   - 成功或明确失败：继续。
   - **未知：停在这里。** 到供应商控制台查明那次请求是否生效，由人记录结论。不能因为等了一段时间、重启过或流量恢复，就当作已解决。
2. 从供应商控制台或 TW1 本机查出真实公网 IPv4，与 DNS 核对。
3. 在「IP Rotation」页签填写并确认当前 IP。

### 4. 审批模式

1. 在页签中启用换 IP 配置，确认预检通过。
2. 查出策略的当前 `revision`，改为审批模式：

```bash
api IPRotationPolicyService/GetIPRotationPolicy '{"serverId":"'"$SERVER"'"}'
REVISION=1     # 上一条命令返回的 revision

api IPRotationPolicyService/UpsertIPRotationPolicy '{"policy":{
  "serverId":"'"$SERVER"'",
  "mode":"IP_ROTATION_POLICY_MODE_REQUIRE_APPROVAL",
  "match":{"alertNames":["TW1LowTraffic"]},
  "revision":"'"$REVISION"'"
}}'
```

更新会替换整份策略，没有写的字段恢复默认值。**策略处于暂停时，不带 `"paused":true` 更新会解除暂停。**

告警到来后，15 分钟内查看并批准：

```bash
api IPRotationPolicyService/ListIPRotationApprovals '{"serverId":"'"$SERVER"'","status":"IP_ROTATION_APPROVAL_STATUS_PENDING"}'

api IPRotationPolicyService/ApproveIPRotationApproval '{
  "id":"iprap_...","expectedCurrentIp":"203.0.113.9","reason":"TW1 切换验证"
}'
```

用下面的验收表检查结果。**至少完整通过一次，再考虑自动模式。**

### 5. 自动模式

按第 4 步的方法重新查出 `revision`，把 `mode` 改为 `IP_ROTATION_POLICY_MODE_AUTOMATIC`，然后授权。建议先给较短的有效期，到期自动停止：

```bash
api IPRotationPolicyService/GrantIPRotationAutoAuthorization '{
  "serverId":"'"$SERVER"'","expiresAt":"2027-01-08T00:00:00Z","reason":"TW1 切换，旧任务已停用"
}'
```

授权绑定换 IP 配置的版本，之后修改配置需要重新授权。

## 验收表

每次换 IP 后逐项检查。前四项显示在操作详情中，**受理成功不等于换 IP 成功**。

| 项目 | 通过标准 | 在哪里看 | 不通过时 |
| --- | --- | --- | --- |
| 供应商受理 `provider_accepted` | 返回约定的成功状态码 | 操作详情 | 未发出或明确拒绝时可重新评估；其余按结果未知处理 |
| 公网 IP 已变 `public_ip_changed` | 新地址与旧地址不同 | 操作详情，再与供应商控制台核对 | 地址没变时不要连续重试 |
| DDNS 已收敛 `ddns_converged` | 域名解析到新地址 | 操作详情，再用外部解析器查询 | 检查谁负责更新 DNS，FishOps 不更新 |
| 业务已恢复 `service_recovered` | `verify_https_url` 证书有效并返回 2xx，不跟随跳转 | 操作详情 | 状态为 `service_unrecovered`：地址已变，按业务故障处理，**不要再换 IP** |
| TLS | 证书域名正确、未过期 | TW1 的 `tls_port` 监控项 | 检查证书是否随地址变化重新加载 |
| 流量恢复 | 告警恢复，双向流量回到正常水平 | Grafana | 告警未恢复时 FishOps 不会再换，需要人工判断 |
| 只换了一次 | 供应商记录与 FishOps 操作一一对应 | 供应商控制台、操作历史 | 多出来的请求说明还有别的执行者，立即执行回滚第 1 步 |

没有配置 `ddns_hostname` 或 `verify_https_url` 时，对应项目显示为跳过，不能算通过。

## 回滚

顺序与切换相反：**先停 FishOps，确认完全停下，再恢复旧任务。**

1. 暂停策略并撤销授权，立即生效：

```bash
api IPRotationPolicyService/PauseIPRotationPolicy '{"serverId":"'"$SERVER"'","paused":true,"reason":"回滚到旧任务"}'
api IPRotationPolicyService/RevokeIPRotationAutoAuthorization '{"serverId":"'"$SERVER"'","reason":"回滚到旧任务"}'
```

   从未授权过时，第二条命令返回 `not_found`，可以忽略。

2. 在「IP Rotation」页签停用换 IP 配置，这样也不能手动发起。已排队但还没发送的操作会以失败结束，不会发送。
3. 确认下面四条**全部**成立：
   - 策略为暂停或停用；
   - 换 IP 配置为停用；
   - 没有待审批的申请（策略暂停后已无法批准，可以拒绝或等它过期）；
   - 最近的操作中没有 `ACCEPTED` 或 `OUTCOME_UNKNOWN`：

```bash
api IPRotationService/ListIPRotationOperations '{"serverId":"'"$SERVER"'","pageSize":20}'
```

4. 把 TW1 当前的真实 IP 同步给旧任务（如果它保存了地址），再恢复旧任务。
5. 观察一个完整的评估周期，确认只有旧任务在动作。

`ACCEPTED` 表示操作还在进行，等它结束。`OUTCOME_UNKNOWN` 见下一节，**处理完之前不要恢复旧任务**。

## 结果未知

请求可能已经生效，也可能没有。FishOps 会一直占用 TW1 的换 IP 名额，不会重发，也不会自动解除。演练中暂停策略、停用配置、删除策略、DNS 已指向新地址、再过 35 天，状态都没有改变。

只能由人处理：

1. 在供应商控制台查明 TW1 的真实地址。
2. 在操作详情中填写观测到的地址完成核查。
3. 实在无法确认时，标记为恢复失败。名额会释放，但当前 IP 仍是未确认状态；再次核实并确认地址之前，FishOps 不会换 IP。

## 演练与复现

Go 演练需要一个一次性的 MongoDB；未设置时会跳过，只运行文档一致性检查。

```bash
# 告警规则：正常、低流量、单向低、边界值、短时低流量、断采
promtool test rules docs/grafana/tw1-low-traffic.rules.test.yml

# 回放、切换顺序、错误顺序、回滚、结果未知
FISHOPS_TEST_MONGO_URI=mongodb://127.0.0.1:27018 \
  go test ./internal/store/ -run TestTW1 -count=1 -v
```

演练使用真实的 Webhook 接收、策略引擎、审批、执行器和 MongoDB，供应商和 DNS 是模拟的。旧任务由一个只会“告警即换 IP”的替身代替，**不能证明真实 `air/auto` 的行为**。

| 测试 | 证明什么 |
| --- | --- |
| `TestTW1RehearsalReplay` | 上面的回放对比表 |
| `TestTW1CutoverKeepsOneExecutor` | 切换和回滚的每一步，一次告警最多由一个执行者处理 |
| `TestTW1WrongOrderRotatesTwice` | 反例：旧任务未停就启用 FishOps，一次告警换两次 IP |
| `TestTW1ShadowPeriodBlocksManualRotation` | 影子期间也不能手动换 IP |
| `TestTW1RollbackStopsAQueuedRotation` | 回滚能拦下已排队的操作 |
| `TestTW1UnknownOutcomeNeverClearsItself` | 未知结果只能由人解除 |

本手册不改变任何默认行为：没有策略的 Server 仍然是停用状态。
