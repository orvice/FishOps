# 换 IP 自动化演练

本例使用虚构的 server-a 和模拟供应商，展示如何验证从旧自动化切换到 FishOps 时的行为。阈值、时间窗口和实例均为测试数据。实际环境的配置、交接记录和回滚命令应保存在私有运维手册中。

## 演练约束

- 对同一台服务器，旧任务和 FishOps 最多只能有一个执行者。回滚时也要先停止当前执行者，确认没有未决请求，再恢复另一个。
- 旧任务停止后，先核实当前 IP 和 DNS。FishOps 无法感知外部任务的执行结果，也不会主动更新 DNS。
- 结果未知时暂停切换，核对供应商记录，避免重复请求。没有策略时默认停用。

## 告警规则

规则和测试在 [`docs/grafana/example-low-traffic.rules.yml`](./grafana/example-low-traffic.rules.yml) 与 [`example-low-traffic.rules.test.yml`](./grafana/example-low-traffic.rules.test.yml)。示例判断收发两个方向的 3 分钟平均速率是否都低于 4 Mbps。使用前替换实例、网卡和 `server_id`，指标名以实际采集为准。

Grafana 托管规则这样配置：

| 设置 | 值 |
| --- | --- |
| 查询 A | 规则文件中 `record` 的表达式 |
| 条件 | A 大于 0 |
| 评估间隔 / 等待时间 | 1m / 5m |
| No Data | **No Data** |
| Error | **Error** |
| 标签 | `server_id=<示例服务器的 ID>` |
| 联络点 | FishOps 的 `POST /api/webhooks/grafana`，见[接收说明](./grafana-webhook-receiver.md) |

- 表达式在流量正常时返回 0，断采时才返回空。不要改成 `... < 4e6`：那样流量正常也返回空，Grafana 会一直报无数据，FishOps 会一直拒绝动作。
- No Data 或 Error 即使误设为 Alerting 或 Keep Last State，FishOps 也会按断采处理，不会换 IP。代价是告警触发期间只要断采过一次，数据恢复后本次告警仍按断采处理，待审批的申请也无法批准，直到告警恢复后重新触发。按上表设置可以避免。

## 回放对比

每一行都由演练测试实际跑出。“参考规则”表示本例的预期行为。“待核对”表示需按环境确认。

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
| 外部换过 IP，FishOps 仍会按旧记录换 | 切换前不在 FishOps 填写当前 IP，未填写时一律拒绝。停用旧任务后再确认 |
| 旧任务的未知结果，FishOps 不知道 | 同上：处理完未知结果，才确认当前 IP |
| 启用时告警已在触发，FishOps 不会补做 | 预期行为。需要立即换时，用页面手动换 IP |
| 没有冷却时间 | 旧任务有冷却时，先用审批模式观察频率，再决定是否启用自动 |

## 演练与复现

Go 演练需要一个一次性的 MongoDB；未设置时会跳过，只运行文档一致性检查。

```bash
# 告警规则：正常、低流量、单向低、边界值、短时低流量、断采
promtool test rules docs/grafana/example-low-traffic.rules.test.yml

# 回放、切换顺序、错误顺序、回滚、结果未知
FISHOPS_TEST_MONGO_URI=mongodb://127.0.0.1:27018 \
  go test ./internal/store/ -run TestExampleServer -count=1 -v
```

演练使用真实的 Webhook 接收、策略引擎、审批、执行器和 MongoDB，供应商和 DNS 是模拟的。旧任务由一个只会“告警即换 IP”的替身代替，**不能证明任何外部任务的实际行为**。

| 测试 | 证明什么 |
| --- | --- |
| `TestExampleServerRehearsalReplay` | 上面的回放对比表 |
| `TestExampleServerCutoverKeepsOneExecutor` | 切换和回滚的每一步，一次告警最多由一个执行者处理 |
| `TestExampleServerWrongOrderRotatesTwice` | 反例：旧任务未停就启用 FishOps，一次告警换两次 IP |
| `TestExampleServerShadowPeriodBlocksManualRotation` | 影子期间也不能手动换 IP |
| `TestExampleServerRollbackStopsAQueuedRotation` | 回滚能拦下已排队的操作 |
| `TestExampleServerUnknownOutcomeNeverClearsItself` | 未知结果只能由人解除 |
