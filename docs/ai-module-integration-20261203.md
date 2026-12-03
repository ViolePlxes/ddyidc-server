# AI 能力模块接入记录（2026-12-03）

> 基线：`v0.1.301`（`781c093`）。本次只提交模块代码与迁移，**不改生产**。

## 1. 改动清单

| 路径 | 说明 |
|---|---|
| `internal/ai/**` | AI 模块全部实现（含单测、MySQL 集成测试、并发/压测用例、schema、uninstall） |
| `internal/shared/migrations/sql/076_ai_module.sql` | 建表迁移（与 `internal/ai/schema.sql` 字节一致） |
| `tools/architecture/automatic-migrations.json` | 登记 076 为 automatic |
| `tools/architecture/schema-checksums.json` | 登记 076 校验和 |
| `internal/billing/balance/balance.go` | 新增 `ai_usage_pay` 扣款类型 + `ai_bill` 业务校验（只增不改） |
| `cmd/aiload/main.go` | 压测工具（TTFT/RPS 分位，线上/预发用） |
| `main.go` | 引入 `internal/ai`；注册路由、cron，并注入 `BalanceSink` |

模块外只多了两处必要接线：`main.go` 与 `billing` 类型白名单。

## 2. 路由

- 客户：`/api/v1/ai/**`（对应任务书 5.1 的 `/api/ai/**`，按平台版本化前缀落地）
- 管理：`/admin/v1/ai/**`（对应 5.2）
- OpenAI：`/v1/chat/completions`、`/v1/embeddings`、`/v1/models`（5.3）

## 3. 上线前必须做的四件事

1. **执行离线迁移**：`ddyidc-server -f etc/config.yaml -migrate`（或平台的迁移流程），确认
   `system.schema_migrations` 里 `076_ai_module.sql` 为 `complete`。
2. **给运行时账号授权**（新增表不会自动继承权限，缺了会在后台看到 500）：
   `mysql --defaults-file=/etc/ddyidc/dba.cnf < deploy/linux/grant-ai-runtime.sql`
   脚本只授予 10 张 `ai_*` 表的读写（无 DDL、无 schema 级权限），两个 loopback principal 都覆盖。
3. **出站白名单**：`config.yaml` 的 `Outbound.Hosts` 增加 `open.chinanetcenter.com`
   与推理入口域名；否则 `pkg/outbound` 拒绝拨号，开通/转发都会失败（错误码 `AI_PROXY_1002`）。
4. **反代**：`api.ddyidc.com` → 本服务时 `proxy_buffering off;`，
   `proxy_read_timeout` ≥ 300s（长流式），并保留 `X-Forwarded-For`。

> 扣款已默认接入平台余额（`ai_usage_pay`）。上线后首个月结前请确认套餐价格与
> 加价倍率已按定价填好，否则不会产生任何账单。

## 4. 首次配置（后台接口，AK/SK 不入 git）

```
PUT /admin/v1/ai/settings
{
  "enabled": true,
  "ak": "<网宿 AccessKeyId>",
  "sk": "<网宿 AccessKeySecret>",
  "upstreamBaseUrl": "https://open.chinanetcenter.com",
  "inferBaseUrl": "",                  // 6.5 确认后填
  "inferPath": "/v1/chat/completions",
  "inferAuthHeader": "Authorization",
  "inferAuthPrefix": "Bearer ",
  "upstreamQps": 1,
  "markup": "1.0000",
  "modelMap": {"gpt-4o-mini": "<上游 modelId>"},
  "overageEnabled": true,
  "logRetentionDays": 90
}
```

配置完用 `POST /admin/v1/ai/reconcile` 验证签名与拉取是否通：
上游返回的 Key 列表与本地比对，签名错会直接报 `AI_PROXY_1004`。

## 5. 验收（本地/预发）

```
go test ./internal/ai/ && go vet ./internal/ai/
python tools/architecture/check_automatic_migrations.py && go test ./tools/architecture/
GOOS=linux go build ./...
```

功能验收顺序：设置 → 建套餐 → 开通客户（返回一次性明文）→ 客户建第二个 Key →
`POST /v1/chat/completions`（非流式）→ `stream:true`（首字节立即返回、逐字输出）→
超额（429 或超额账单）→ 停用 Key（401）→ 删除客户（上游 Key 同步删除）。

## 6. 回滚

1. `main.go` 去掉 `internal/ai` 注册与 `WithBillingSink` 一行并发布（模块不再加载）；
2. 需要彻底清理时执行 `internal/ai/uninstall.sql`（不可逆，先备份 `ai_*`）；
3. `076_ai_module.sql` 已登记 checksum，不要修改历史文件，要改就新增 077；
4. `billing` 的 `ai_usage_pay` / `ai_bill` 分支可以保留——没有 AI 账单时永远走不到。

## 7. 真机验证与压测数据（2026-12-03）

| 项 | 结果 |
|---|---|
| 真实上游只读联调 | `models=157（全部 trial）`、签名通过、`keys total=1` |
| 推理入口契约 | `https://api.edgecloudapp.com/v2/llm/openai/chat/completions` + `Bearer sk-…` 已验证；trial 额度耗尽，成功链路待正式额度 |
| 签名规则修正 | GET 必须无 body（带 `{}` 会 462）；成功码是 `200`（文档写 `0`） |
| 额度并发 | 1000 并发 × 5 token → `quota_used=5000`；50 次同 request_id 重放只计一次 |
| 转发延迟 | 100 并发 SSE：转发层额外 TTFT p95 ≈ 5ms；200 并发 p95 ≈ 10ms（要求 <30ms） |
| 计费链路 | 月结套餐费+超额两笔账单经 `ai_usage_pay` 扣款，幂等由 `tx_no` 保证 |

复跑命令都写在 `internal/ai/README.md` 第 8 节。
