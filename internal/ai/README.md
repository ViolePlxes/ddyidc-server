# AI 能力模块（internal/ai）

对外提供 OpenAI 兼容的模型调用能力，按套餐 / 按量计费，与「云服务器」「域名」同级，
**整块可拆卸**：删除 `internal/ai` 目录 + `main.go` 里四行注册 + 执行 `uninstall.sql` 即完成卸载。

对应任务书：`ddyidc-ai-module/TASKBOOK.md`（v1.0）。

## 1. 目录与职责

| 文件 | 职责 |
|---|---|
| `handler.go` | 唯一挂载点 `RegisterHandlers`，客户 / 管理端路由与 JWT 鉴权 |
| `openai.go` | `/v1/*` OpenAI 兼容入口（错误体也按 OpenAI 规范） |
| `proxy.go` | 鉴权 → 额度预检 → 模型映射 → 记账（`Settle`，request_id 幂等） |
| `relay.go` | 上游推理转发：SSE 逐块透传、usage 旁路解析、空闲超时 |
| `provision.go` | 开通 / 建 Key / 改 Key / 删 Key / 限额三件套 |
| `admin.go` | 管理端：账户、套餐、账单、重置、关闭 |
| `client.go` | 客户控制台数据：概览、Key、用量、明细、账单、模型 |
| `billing.go` | 小时聚合、月度结算、扣款、日志清理 |
| `sync.go` | 额度同步队列重试、上游 Key 对账 |
| `provider.go` / `provider_wangsu.go` | 上游抽象与网宿实现（**只有这一层出现网宿域名/路径/字段**） |
| `signature.go` | CNC-HMAC-SHA256 签名（实测坑写进注释） |
| `settings.go` / `model.go` / `money.go` / `quota_counter.go` | 设置、模型、金额、额度计数 |
| `schema.sql` | 建表 DDL（与 `076_ai_module.sql` 字节一致，`schema_test.go` 守护） |
| `uninstall.sql` | 卸载删表脚本 |

## 2. 路由

客户（需登录 JWT，`customer`）：
`GET /api/v1/ai/status|account|keys|usage|logs|bills|models|plans`、
`POST /api/v1/ai/keys`、`PUT|DELETE /api/v1/ai/keys/:id`

管理端（JWT，`admin`）：
`GET|PUT /admin/v1/ai/settings`、`GET|POST /admin/v1/ai/accounts`、`PUT|DELETE /admin/v1/ai/accounts/:uid`、
`POST /admin/v1/ai/accounts/:uid/reset`、`GET /admin/v1/ai/keys?uid=`、
`GET|POST /admin/v1/ai/plans`、`PUT|DELETE /admin/v1/ai/plans/:id`、
`GET /admin/v1/ai/bills`、`POST /admin/v1/ai/bills/:id/charge`、
`GET|POST /admin/v1/ai/reconcile`、`POST /admin/v1/ai/quota-sync`

OpenAI 兼容（客户自带 `Authorization: Bearer sk-ddy-...`）：
`POST /v1/chat/completions`、`POST /v1/embeddings`、`GET /v1/models`

> 对外域名：`api.ddyidc.com/v1/*` 反代到本服务；nginx 必须 `proxy_buffering off;`
> 并设置 `X-Accel-Buffering: no`（模块已主动下发该响应头）。

## 3. 数据表（system 库，全部 `ai_` 前缀）

| 表 | 说明 |
|---|---|
| `ai_settings` | 单行设置（id=1）：开关、AK/SK（加密）、推理入口、模型映射、加价倍率、QPS |
| `ai_plan` | 套餐：月额度、月费、超额单价、模型范围 |
| `ai_account` | 1 客户 1 条：状态、套餐、当月已用、账期、上游 LLM ID |
| `ai_key` | 客户 Key：前缀、SHA-256、上游 Key ID / 密文 / 限额 ID、IP 白名单 |
| `ai_usage_log` | 调用明细：token、耗时、状态码、成本、售价、usage 来源 |
| `ai_usage_daily` | 日汇总（小时任务聚合） |
| `ai_quota_sync` | 额度同步队列（失败重试，最多 8 次） |
| `ai_bills` | 月度账单：套餐费 / 超额，状态 pending→charged/failed |
| `ai_reconcile_records` | 对账记录（上游有本地无＝告警） |
| `ai_admin_audits` | 管理端操作审计（admin_id、动作、载荷、来源 IP） |

## 4. 上游对接（网宿边缘 AI 网关）

- 管理 API：`https://open.chinanetcenter.com`，路径 `/api/v2/ai/{models,keys,key-groups,quotas,llms}`
- 鉴权：`CNC-HMAC-SHA256`，必须带 `x-cnc-auth-method: AKSK`
- 真机实测（2026-12-03，`provider_real_test.go` 可复跑），已在代码与单测中固化：
  1. **GET 必须不带 body**，签名用空串哈希；带 `{}` 会 462 签名错误；
  2. `POST/PUT/DELETE` 带不带 body 都能过鉴权，写操作统一补 `{}`；
  3. 只有 GET/HEAD 把 QueryString 纳入签名，且必须与 URL 完全一致；
  4. 时间戳误差 > 5 分钟直接失败，服务器需 NTP；
  5. **成功码真机是 200**（文档示例写 `"0"`），两种都要认；
  6. 创建 Key 只返回 `id`，Key 明文要再 `GET /api/v2/ai/keys/{id}` 取。
- 真实联调结果：`models=157（全部 trial）`、`keys total=1`，签名/限频/解析与真机一致。
- 限频：单账号 300 次 / 5 分钟 → 进程内令牌桶 + 连续 5 次失败熔断 60 秒；
  创建类调用走不重放连接；仅 5xx / 超时重试，最多 2 次。
- 出站策略：必须把 `open.chinanetcenter.com` 与推理入口域名加入 `config.yaml` 的
  `Outbound.Hosts`，否则 `pkg/outbound` 会拒绝拨号（这是平台统一的网络边界，不是模块行为）。
  流式转发使用独立的 transport：保留 `outbound` 的目标校验，但**不设连接池上限**
  （SSE 一条连接占用整个生成时长，池上限会把并发压成排队——压测里实测过）。

### 4.1 推理入口（2026-12-03 已从控制台核对）

控制台「模型配置」页给出的调用信息（截图核对）：

```
Base URL   https://api.edgecloudapp.com/v2/llm
OpenAI     POST /openai/chat/completions      Authorization: Bearer <sk-...>
OpenAI 兼容 POST /chat/completions            Authorization: Bearer <sk-...>
Anthropic  POST /anthropic/messages           X-Api-Key + anthropic-version: 2023-06-01
Responses  POST /openai/responses             （OpenAI Responses 协议）
```

因此后台推荐配置：

| 设置项 | 值 |
|---|---|
| `inferBaseUrl` | `https://api.edgecloudapp.com/v2/llm` |
| `inferPath` | `/openai/chat/completions` |
| `inferAuthHeader` | `Authorization` |
| `inferAuthPrefix` | `Bearer ` |
| `embeddingsPath` | 上游暂未提供，留默认即可（调用会返回上游 404） |

真机结论：路径与鉴权已验证（`TestRealInferenceGatewayContract`），上游错误体是
OpenAI 结构 `{"error":{"message","type":"aigateway_error"}}`；当前账号 trial 额度已耗尽
（`test customer quota exceeded or expired`），成功链路等正式额度后再验收。
`inferBaseUrl` 为空时 `/v1/*` 仍返回 503 `AI_RELAY_1001`（显式失败，不伪装成功）。

## 5. 计费口径

- 套餐内：`billed = 0`，仍记录 `cost`（成本 = 售价 / `markup`，等上游给正式单价后改成按模型价目表）。
- 超出套餐且开启超额计费：`billed = tokens/1000 × plan.over_price_per_1k`。
- 月度结算（`RunMonthlyClose`）：套餐月费 + 超额用量生成 `ai_bills`，逐张调 `BillingSink`。
- **默认已接平台余额**：`ai.NewBalanceSink(db.G)`，`type=ai_usage_pay`、`channel=ai`、
  `refType=ai_bill`、`refId=账单 ID`；billing 类型白名单与 `verifyBusiness` 已登记。
- 余额不足：余额引擎返回 `ErrInsufficient`，账单 `failed`，账户转 `status=2` 并停上游 Key；
  充值后管理端重扣或下一轮月结自动恢复（`resumeArrearsAccounts`）。
- 想停用扣款：删掉 `main.go` 里 `aiSvc.WithBillingSink(...)` 一行即可，账单退回 `pending`。

## 6. 定时任务（跟随 cron 领导者 + Redis 分布式锁）

| 任务 | 周期 | 动作 |
|---|---|---|
| `ai_quota_sync` | 5 分钟 | 重试额度同步队列 |
| `ai_usage_hourly` | 10 分钟 | 聚合日汇总 + 校准 `quota_used` |
| `ai_monthly_close` | 1 小时 | 跨月账户结算、扣款、账期切换 |
| `ai_log_cleanup` | 6 小时 | 按 `logRetentionDays` 删明细 |
| `ai_reconcile` | 每天 03:00 | 上游全量 Key 对账 |

## 7. 安全约束

- AK/SK 只以 AES-GCM 密文入库（`Crypto.AESKey`），接口只回 `akMasked`；
- 客户 Key 明文只在创建时返回一次，库里只有 SHA-256；
- 上游 Key 明文加密存储，仅转发时解密，日志按 `sk-****` 脱敏；
- 上游错误原文只进日志，客户只看到自己的中文错误 + `errorCode`；
- 跨账户访问一律 403（`keyOf` / `accountByUID` 双重校验）。

## 8. 验证

> 部署前先执行 `deploy/linux/grant-ai-runtime.sql`：运行时账号按表授权，新表不会自动继承，
> 缺权限时后台接口会返回 500（服务端日志 `ai request failed`）。

```bash
go test ./internal/ai/            # 签名金标准、SSE 解析、转发、计价、白名单、DDL 一致性
go vet ./internal/ai/
python tools/architecture/check_automatic_migrations.py
go test ./tools/architecture/     # 含"迁移清单/校验和"门禁
GOOS=linux go build ./...         # 交叉编译（本机 Windows 用）

# 真实上游只读联调（模型列表 + Key 列表，需凭据）
AI_REAL_AK=... AI_REAL_SK=... go test ./internal/ai -run TestRealUpstreamReadOnly -v

# 需要隔离 MySQL：额度并发不超卖 + 全链路 + HTTP 层（真实 go-zero 路由）
FOUNDATION_MYSQL_SOCKET=/tmp/ddyidc-foundation-xxx/mysql.sock go test ./internal/ai -run 'TestAIModuleDatabase|TestQuotaConcurrentSettlement|TestAIHTTPLayer' -v

# 转发层压测（本机 loopback，200 并发流）
AI_LOAD_TEST=1 AI_LOAD_STREAMS=200 go test ./internal/ai -run TestRelayLoad -v

# 线上/预发压测（建议 Linux 侧跑，Windows loopback 300 并发会撞本地 socket backlog）
go run ./cmd/aiload -base http://127.0.0.1:8080 -key sk-ddy-xxx -n 1000 -c 100
```

本机实测（2026-12-03）：

| 项 | 结果 |
|---|---|
| 真实上游 | `models=157（全 trial）`、签名通过、`keys total=1` |
| 推理入口 | 路径/鉴权头/错误体契约已验证；trial 额度耗尽，成功链路待正式额度 |
| 额度并发 | 1000 并发 × 5 token → `quota_used=5000` 精确；50 次同 request_id 重放只计一次 |
| HTTP 层 | 真实路由 + JWT：开通→建 Key→停用→跨客户 404/401→设置掩码→/v1/models→/v1/chat 503→对账 |
| 转发延迟 | 100 并发 SSE：转发层额外 TTFT p95 **5-6ms**（任务书要求 <30ms）；200 并发 p95 10ms |
| 计费 | 月结生成套餐费+超额两笔账单，`ai_usage_pay` 扣款经 `BalanceService.Change` 幂等 |

## 9. 已知边界（v1 明确不做）

1. 推理入口未确认前，`/v1/*` 返回 503（显式失败）；入口参数一旦确认只改后台配置；
2. 上游不回传 usage 时按字符数估算，`ai_usage_log.usage_source=estimated` 可区分；
3. `ai_usage_log` 未做 MySQL 分区，用 90 天清理任务 + `(uid, created_at)` 索引替代；
4. 不做内容审核（任务书列为二期）；
5. 控制台页面在 `ddyidc-web`：客户 `/console/ai`、管理端 `/admin/ai`（本仓库只提供 API）；
6. 生产代码单函数均 ≤50 行；测试场景函数（如 `TestAIModuleDatabase`）保留较长，
   因为它们是一步步的业务剧本，拆碎反而难读。
