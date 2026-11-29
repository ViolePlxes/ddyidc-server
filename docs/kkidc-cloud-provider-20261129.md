# 快快云（kkidc）弹性云服务器供应商模块

> 模块 ID：`kkidc` · 版本 1.0.0 · 契约版本 1
> 代码：`internal/upstream/provider/kkidc/**`、`internal/upstream/provider/factory.go`（注册行）
> 状态：**开通已真机验证通过（2026-11-29，实扣 ¥19）；续费与退货仍待验证（余额不足 / 上游未开退货权限）**
> 关联任务书：`D:\ddy\ddyidc\系统开发地图\06-开发接手\任务书-kkidc云服务器对接-20261129.md`

## 一、凭据与配置字段

上游只认两个凭据，平台侧复用既有的加密列（AES-GCM 落库，`common.suppliers.token/secret`）：

| 模块配置字段 | 页面标签 | 落到 `common.suppliers` | 用途 |
|---|---|---|---|
| `url` | 接口地址 | `url` | 固定 `https://ecs-agent-api.kkidc.com`（仅正式环境，无沙箱） |
| `token` | 访问密钥（Identity） | `token`（加密） | 请求头 `Identity` |
| `secret` | 安全密钥（签名密钥，32 位） | `secret`（加密） | 签名 `&key=` 与 AES-256-ECB 密钥 |

> **为什么不是 `apiKey/apiSecret`**：适配器契约 v1 的 `RegisterModule` 只接受
> `url|username|token|secret` 四个凭据字段（`internal/upstream/provider/modules.go:37`），
> 其它字段名会直接注册失败。任务书原稿写的 `apiKey/apiSecret` 无法落地，落地为
> `token`（访问密钥）+`secret`（安全密钥），语义与上游一一对应。
> `secret` 必须为 32 字符，否则 AES 加密密码会失败并给出中文提示。

## 二、接口清单（全部已验证或来自上游官方插件）

页面号对应 `https://opendocs.kuaikuaicloud.com/web/#/15?page_id=<ID>`；
SPA 正文可用 `https://opendocs.kuaikuaicloud.com/server/index.php?s=/api/page/info&page_id=<ID>` 直接取。

| 用途 | 方法 | 路径 | 文档 |
|---|---|---|---|
| 线路列表 | POST | `/api/v1/region/enable_line_list` | 5.2.1 / 297 |
| 线路规格 | POST | `/api/v1/region/line_config_list` | 5.2.2 / 298（**本模块不使用**，见第六节） |
| 镜像列表 | POST | `/api/v1/region/enable_mirror_list` | 5.2.3 / 299 |
| 线路机型库存 | POST | `/api/v1/region/inventory` | 5.2.4 / 338 |
| 套餐配置 | POST | `/api/v1/config/plan_list` | 5.2.5 / 377 |
| 购买询价 | POST | `/api/v1/query_price/buy` | 5.3.1 / 260 |
| 续费询价 | POST | `/api/v1/query_price/renew` | 5.3.2 / 262 |
| 升级询价 | POST | `/api/v1/query_price/ins_price` | 5.3.3 / 365（二期） |
| 开通 | POST | `/api/v1/buy` | 5.4.1 / 261 |
| 续费 | POST | `/api/v1/renew` | 5.4.2 / 263 |
| 实例信息 | POST | `/api/v1/instance/info` | 5.4.3 / 264 |
| 开关机重启 | POST | `/api/v1/instance/control` | 5.4.4 / 265 |
| 重置密码 | POST | `/api/v1/instance/reset_pwd` | 5.4.5 / 266 |
| 远程连接 | POST | `/api/v1/instance/console` | 5.4.6 / 267 |
| 实例监控 | POST | `/api/v1/instance/monitor` | 5.4.7 / 268 |
| 重装系统 | POST | `/api/v1/instance/reinstall` | 5.4.8 / 269 |
| 流量包 | POST | `/api/v1/instance/traffic_package` 等 | 5.4.9 / 273（未用） |
| 实例升级 | POST | `/api/v1/upgrade*` | 5.4.14 / 366（二期） |
| 安全组 | POST | `/api/v1/security_group/*` | 5.6.1–5.6.8（二期） |
| 快照 | POST | `/api/v1/snapshot/*` | 5.9 / 5.10（二期） |
| **退货（仅插件）** | POST | `/api/v1/instance/refund` | **无文档页**，来自插件 `kky_ecs v1.3.3` |

**`/api/v1/instance/refund` 的来源**：上游官方魔方插件 `kky_ecs_v1.3.3.zip`
（`https://kkecs.oss-cn-hangzhou.aliyuncs.com/kky_ecs_v1.3.3.zip`）在
`idcsmart_kky_ecs/IdcsmartKkyEcs.php::refund()` 中调用它，参数 `instance_id` +
`refund_reason`（≤255 字），对应插件更新说明「商品管理-接口管理-高级规则支持退货同步上游开关」。
本文档把它记为**存在但未验证**：`destroyVerified=false` 时模块拒绝调用（见第七节）。

## 三、协议细节

### 3.1 请求与签名

```
POST https://ecs-agent-api.kkidc.com<path>
Header: Identity: <访问密钥>
Content-Type: application/json
Body: { ...业务参数, request_time: "yyyy-MM-dd HH:mm:ss", sign_type: 1, sign: "<md5>" }
```

签名（`kkidc.Sign`）：

1. 取全部业务参数，跳过 `sign`、`sign_type` 与空值；
2. 按参数名 ASCII 升序，拼 `k=v` 用 `&` 连接；
3. 末尾追加 `&key=<安全密钥>`；
4. `md5(整串)` 小写十六进制。

上游 Go/PHP 示例额外跳过"数值 0"。本模块**从源头就不发 0 值**（`putInt` 省略 0、
`putString` 省略空串），因此签名输入与实际发出的 body 永远一致。
回归向量：`md5("line_id=1&months=3&request_time=2024-04-01 00:00:00&key=<secret>") = a614a0429424787bcac735d6116283d2`。

**请求体类型（真机验证结论，2026-11-29）**：数字参数必须是 **JSON number**，带引号的字符串会被拒
（`sign_type:"1"` → `签名类型不能为空！`）。`encodeBody` 按白名单输出 24 个整数参数为 number，
其余（`mirror_id`、`client_token`、`password`、`system_disk_data`、`data_disks_data`…）保持字符串；
签名始终使用字符串形态，与上游示例一致。回归测试：`TestRequestBodySendsIntegersAsNumbers`。

### 3.2 敏感字段（密码）

`AES-256-ECB(安全密钥) → base64 → urlencode`，PKCS#7 填充。上游返回的实例密码也是这个形态
（例：`%2B6vu5T5tQzZK6kuzy2EI4A%3D%3D`），所以本模块能给出**可读密码**：`DecryptSecret` 反解。
回归向量（密钥 `0123456789abcdef0123456789abcdef`、明文 `Example#2026`）：
`3f%2FOgHTyuF1ZAk86pu4erQ%3D%3D`。
密码规则在**扣费之前**本地校验：8–30 位，大写/小写/数字/特殊字符（`!@#%^*_+-=[]{},./?`）
至少含三类，不合格直接拒绝，不让上游在扣费后才拒。

### 3.3 返回

`{code, msg|message, data}`；`code != 200` 即失败。码表：

| code | 含义 | 模块处理 |
|---|---|---|
| -1 | 失败（含验签失败） | 提示核对访问密钥/安全密钥 |
| 200 | 成功 | 解析 `data` |
| 400 | 参数校验不通过 | 提示检查所选配置 |
| 402 | 该账号权限不足 | 提示联系上游开通线路 |
| 404 | 信息不存在 | 提示实例或配置不存在 |
| 10001 | 业务失败 | 透出**经消毒**的上游短句（≤80 字、无 URL/凭据/长串），否则只给码 |

## 四、模块能力矩阵

`factory.go` 注册的 `Capabilities`：

| 能力 | 值 | 说明 |
|---|---|---|
| catalog | implemented | 16 条线路 → 16 个商品 |
| configuration | implemented | `plan_list` 驱动配置器 |
| quote | implemented | `query_price/buy` 实时原价 |
| purchase | **implemented**（2026-11-29 真机验证） | 一次真实开通：询价 19.00 = 实扣 19.00，实例落库、状态收敛、全动作可用 |
| renewal | **pending_verification** | 只验证了询价（余额不足未实扣）；`renew` 直接扣费，需充值后补一次 |
| instance | implemented | 详情/状态/开关机/重启/改密/重装/监控（全部真机通过） |
| remote | implemented | `instance/console` 一次性地址（平台代理，客户看不到上游域名） |
| destroy | **pending_verification** | 退货接口存在但账号返回"权限不足，请联系商务开通" |
| webhook | unsupported | 上游明确"不支持回调，请轮询" |

只读能力（目录/询价）随时可用；`renewal` 未改成 `implemented` 前，续费入口仍按未验证处理。

## 五、目录与配置器

- **商品 = 线路**（`line_id`），共 16 个；与西部数码"一机房一商品"同构，避免 3984 个套餐无法建商品。
- 商品名 = `弹性云服务器 · <区域名>`（常量 `productBrand`，见第十六节）；真实价格一律走 `Quote`。
- 配置项 ID（写入订单快照，**不得重号/改号**）：

| ID | 字段 | 类型 | 来源 |
|---|---|---|---|
| 201 | `bill_method` | select | 线路同时存在固定带宽与按量计费时才出现 |
| 202 | `zone` | select | `available_zone_id` |
| 203 | `cpu_model` | select | `cpu_model_id` |
| **300+机型** | `spec` | select | **每个机型一个规格下拉**，值 = `CPU×1000+内存G`；`visibleWhen` 绑定 203 |
| 206 | `net_type` | select | `net_type_id`（线路内多网络类型并存，必须选） |
| **501/502** | `bandwidth` | qty | **按计费方式各一个**，区间 = 该计费方式下所有规格允许范围的交集；交集为空则不出现 |
| 208 | `protect` | select | 该套餐 `protect_rule` 的档位；线路只有 0 档时不出现 |
| 209 | `system_disk` | qty | 该套餐 `disk_rule`（属性=1） |
| 210 | `data_disk` | qty | 该套餐 `disk_rule`（属性=2）；0=不挂盘 |
| 211 | `image` | select | 镜像 ID（见下） |

- **204/205 已停用（只读兼容）**：2026-11-30 之前把 机型/CPU/内存 做成三个独立下拉，
  造成"配置组合 480 种、真实在售只有 107 种"——客户改任何一项都会落到不存在的组合，
  询价必然失败（"该线路不支持所选机型、CPU、内存与网络类型的组合"）。
  现改为**一个机型 + 每个机型一个规格下拉**（`optSpecBase=300`，值 `CPU×1000+内存`）。
  旧的 204/205 快照仍可解析（`specOf` 先读规格、再回退 204/205）。
- **规格与机型必须匹配**：请求里带了非当前机型的规格项，直接拒绝
  （"配置项与所选机型不匹配，请重新选择"），避免按 A 机型计价、按 B 机型下单。
- **带宽按计费方式拆分**：同一线路上"固定带宽"各规格区间不同（线路 9 为 3–100），
  "按量计费"恒为 30，全局单一区间不存在。因此每个计费方式一个带宽控件（ID 501/502，
  `visibleWhen` 绑定 201）；交集为空时不出控件，回落到**所选规格自己的默认带宽**。
  系统盘/防护同理：缺省取所选套餐的默认值，而不是参考套餐的。
- **短缓存**：`plan_list`、镜像列表、订单页四个周期价按"账号+线路"缓存 **10 秒**
  （`catalogueTTL`），把一次询价的上游调用从 9 次降到 3 次（≈3s → ≈0.9s）。
  **报价本身永远实时**，缓存只服务目录与订单页展示。
- **镜像**：`enable_mirror_list` 对每条线路返回同一批版本，但每个版本带 `exclude_line`。
  上游**不会**按 `line_id` 过滤，必须本地过滤（例：线路 4 排除 CentOS 6.9、线路 1 排除 OpenClaw）。
  另外按名称过滤**快卫士**镜像（`excludedImageKeywords`，上游预装安全组件的模板不卖）。
  镜像选项值直接用上游四位数字 ID（`0015`→15），全局唯一且稳定，订单快照不会漂移。
- **套餐身份** = `(可用区, 机型, CPU, 内存, 网络类型, 计费方式)`。线路 5、7 存在完全重复的行，读取时按该键去重。
  组合不成立时**在询价前**拒绝并给中文提示（"该线路不支持所选机型、CPU、内存与网络类型的组合"）。
- **配置唯一来源是 `plan_list`**：`line_config_list` 返回的系统盘边界与套餐规则不一致，
  以 `plan_list` 为准（任务书第十六节风险已确认）。

### 5.1 上游套餐 = 本地规格（v0.1.286）

供应商只卖固定的「机型 + CPU + 内存」套餐，没有自由选配。适配器实现可选的
`contracts.PackageProvider`（`packages.go`），把 `plan_list` 折叠成套餐：

- 一条线路 107 个套餐（线路 9）/ 48 个（线路 22）/ 251 个（线路 1），同 CPU 内存、
  不同机型的套餐用 `名称 · 机型` 消歧；
- 计费方式不拆规格（固定带宽 / 按量计费仍是配置项）；售罄套餐不进规格；
- 每条套餐带 `Config`（`203`=机型、`300+机型`=CPU×1000+内存），下单时可还原成唯一套餐。

平台侧：对接与目录同步时把套餐写成**本地规格**（`product.product_specs`，新增
`package_key` / `upstream_config` 两列），一条线路的商品因此有 N 个规格卡片；
`ReplaceSpecs` 拒绝手工编辑上游商品的规格（提示"由上游套餐同步生成"）。
前端按规格里的 `upstreamConfig` 锁定对应配置项（隐藏输入、报价与下单自动带入）。

为了支持这一点，`20261130_upstream_multi_spec.sql` 撤销了 20260913 的
"一商品一规格"唯一索引；本地直营商品仍由代码强制一商品一规格。

## 六、计费周期

平台只卖四种周期（`internal/upstream/service/quote.go:206` 白名单）：月付 1、季付 3、半年付 6、年付 12。
上游额外支持 2/4/5/7/8/9/24/36 个月；等平台周期词表扩展后自动可用（`selection.go` 的 `vendorMonths` 已按上游规则实现）。

## 七、采购、续费、退货

### 7.1 开通（`CreateOrderContext`）

```
校验参数/周期/密码 → 拉 plan_list + 镜像 → 解析订单快照 → query_price/buy 询价
  → 比签名 ProcurementCeiling（不超才继续）→ 原价≥代理价校验
  → checkpoint("payment") → 只发一次 /api/v1/buy → checkpoint("paid", instance_id)
  → 最多 6×5s 轮询 instance/info 至 running（失败不影响订单）
```

- **无余额接口**：不实现 `BalanceProvider`；余额不足只能从 `buy` 的报错读出，
  归类 `insufficient_balance`（已加入 `contracts/procurement_failure.go` 白名单），
  `RequestWritten=true`，平台标待核对，**禁止自动重试**。
- `client_token`：取自本地实例/订单号的字母数字串（`dy…`，≤64 位），同一单元重试时保持不变。
- `buy_num` 固定 1（上游上限 5，平台"一单一台"取交集）。
- `system_disk_data` / `data_disks_data` 为 JSON 字符串：`{"type":"SSD","size":N}` / `[{"type":"SSD","size":N}]`。
- 传输异常 / HTTP 5xx / 返回不可解析 → `ProcurementFailure{RequestWritten:true}`，平台标待核对，不重试。

### 7.2 续费（无发票模型）

- `RenewalQuotesByID`：`query_price/renew` 逐周期取价，原价 < 代理价的周期不报；
- `CreateRenewalInvoiceByID`：**只复核不扣费**，返回合成账单 `rv:<base64url(实例号)>:<cycle>:<months>`；
- `PayRenewalInvoice`：解析合成账单 → 调 `/api/v1/renew`（唯一扣费点），到期时间由随后的实例详情同步；
- **不实现 `RenewalInvoicePreparer`**（上游调用即扣款，必须等客户付完款）。

### 7.3 退货 / 销毁

- 上游文档 5.4 系列没有删除/退订接口；官方插件用 `/api/v1/instance/refund` 实现"退货同步上游"。
- 本模块实现该调用，但由包内 `destroyVerified=false` 关闭：
  - `InstanceCapabilities.Destroy=false`，前端不显示销毁动作；
  - `TerminateHost` / 动作 `destroy` 返回「该实例暂不支持自助销毁，请提交工单由客服处理」；
  - 在真实账号验证过一次退货后，把 `instance.go` 的 `destroyVerified` 置 `true`，
    并把 `factory.go` 的 `Capabilities` 增加 `"destroy": "implemented"`，即完成升级。
- **2026-11-29 实测结论**：接口存在，但本账号调用返回 `10001 权限不足，请联系商务开通`——
  即"接口有、权限无"。要先请上游商务为账号开通退货权限，才能走上面的升级流程。
- 默认策略：平台"销毁+退款"对 kkidc 实例走人工（本地结束服务权益 + 运营到面板处理）。

## 八、实例身份桥接（平台侧改动）

上游实例号是字符串（`kk-3T62fmoe9UWm…`），而 `contracts.InstanceProvider` 历史上只收 `int64`，
平台各处用 `parseHostID(h.UpstreamInstanceID)` 转换，非数字会变成 0 → 所有实例读取失败。

本次新增**通用**桥接（不是 kkidc 专用分支）：

- `contracts/identity.go`：`StringIdentityProvider`（detail/status/action/monitor）、
  `StringRenewalProvider`（quotes/invoice）；
- `internal/instance/service/upstream_identity.go`：`hostDetail / hostStatus / hostAction / hostMonitor /
  hostRenewalQuotes / hostCreateRenewalInvoice`；
  **能解析为正整数就走原 int64 路径（数字适配器行为完全不变），否则才用字符串接口**；
- `instance/service` 30 处调用点改为走桥接；`go test ./internal/instance/... ` 全绿，证明数字路径未变。

对外行为：`instance.upstream_instance_id` 继续保存上游原始字符串，详情里的 `ID` 与之一致，
平台现有的 `detail.ID != h.UpstreamInstanceID` 一致性校验照常生效。

## 九、错误码与运维口径（客户只看到右两列的中性文案）

| 现场提示（客户可见） | 真实原因 | 运营处理 |
|---|---|---|
| 服务配置尚未完成，请联系客服 | 缺 url/token/secret | 供应商页补齐并"连接测试" |
| 服务校验未通过，请联系客服处理 | code -1（含验签失败） | 核对访问密钥/安全密钥（尤其 secret 是否 32 位）；确认数字参数按 number 发送 |
| 服务暂时无法完成该操作（错误码 N） | 其他非 200 码 | 拿码查上游文档 |
| 所选配置未通过校验，请返回重新选择 | code 400 | 让客户重选配置 |
| 该区域当前不可用，请联系客服 | code 402 | 联系上游开通线路权限 |
| 该线路不支持所选机型、CPU、内存与网络类型的组合 | 组合不在 `plan_list` | 换线路必须重取规格 |
| 所选规格已售罄 | `is_sellout=1` | 换配置 |
| 商品成本高于售价，已阻止销售，请联系管理员 | 原价 < 代理价 | 停售该商品或调价 |
| 采购失败 [stage=payment code=insufficient_balance] | 代理账户余额不足 | 充值后人工重试，**不自动重试** |
| 实例编号无法识别，请刷新页面后重试 | 走了 int64 路径 | 说明桥接未生效，检查调用点 |
| 该实例暂不支持自助销毁，请提交工单由客服处理 | `destroyVerified=false` | 控制台人工退订 |

> 上游自述短句只在 `safeMessage` 判定"无品牌、无 URL、无凭据、≤80 字"时才附加在提示后，否则丢弃。

## 十、验证步骤（真实环境，无沙箱）

### 10.1 只读验证：**已完成（2026-11-29）**

`TestLiveReadOnly`（`live_test.go`，`KKIDC_LIVE=1` 才运行，默认 skip 并已登记
`tools/security/integration-skips.json`）对生产只读执行通过，证据见
`D:/ddoidc/deploy-notes/kkidc-readonly-live-20261129.md`：

| 项 | 结果 |
|---|---|
| 签名 + `Identity` 头 | 通过（连接测试） |
| 线路目录 | **16** 个商品 |
| 配置器 | 10 个选项（美国洛杉矶起价 **¥29**） |
| 订单页 | 4 个周期、**32** 个镜像（原始 35 个中 3 个被 `exclude_line` 排除，证明本地过滤生效）、5 个分组 |
| 厦门BGP 2C4G/10M/50G/30G 月付 | 原价 **158.00** = 代理价 158.00 |
| 防护为 0 的线路（香港超精品 line 6） | 询价通过 **53.00**（不传 `protect` 上游接受） |
| 流量计费（香港混合型 line 9） | 询价通过 **19.00** |
| 库存 | 美国洛杉矶 = 在售 |

**期间修复的真实缺陷**：请求体把整数参数当字符串发（`sign_type:"1"`），上游判为"签名类型不能为空"。
现已按文档类型发送，见第三节。

### 10.2 一次性付费开通：**已完成（2026-11-29，实扣 ¥19.00）**

`TestLiveCreateTrial`（`live_create_test.go`，`KKIDC_LIVE=1` + `KKIDC_LIVE_CREATE=1`，写入 allow-once
标记后才扣费）与 `TestLiveInstance`（`KKIDC_LIVE_HOST=<实例号>`，只做免费动作）在生产执行。
证据：`D:/ddoidc/deploy-notes/kkidc-trial-provision-20261129.md`。

| 项 | 结果 |
|---|---|
| 开通 | 通过：`quote → payment → paid`，只写一次；香港混合型 1C1G 按量计费月付 **19.00** |
| 询价 = 实扣 | **19.00 = 19.00** |
| 状态收敛 | `pending`（1/2）→ `running`（4），约 3 分钟 |
| 实例详情 | 通过：`69.165.75.243`、`Ubuntu_16.04_x64`、到期 `2026-12-29`、可读密码（创建完成后出现）、配置 5 项 |
| 开机/关机/重启/改密/重装/远程 | 全部通过（必须串行，等状态回落再发下一个）。关机后状态确认 `stopped`、开机后回到 `running`；重置密码 10 秒内回显的密码与发送值一致；重装后系统由 `Ubuntu_16.04_x64` 变为 `Ubuntu_22.04_x64`、IP 不变 |
| 监控 | 通过：`available=true` |
| 续费询价 | 通过：19.00 / 57.00 / 114.00 / 228.00 |
| 续费实扣 | 未执行（余额 ¥11 < ¥19），只验证询价 |
| 退货 | 失败：`10001 权限不足，请联系商务开通` → `destroy` 能力保持关闭 |

**本轮真机抓到并修复的三个缺陷**（单测与假服务器都无法发现）：

1. **数字参数被当成字符串发送** → `sign_type:"1"` 被判"签名类型不能为空"，所有调用都会失败。
   修：`encodeBody` 按白名单输出 JSON number（回归 `TestRequestBodySendsIntegersAsNumbers`）。
2. **默认镜像选中 Windows** → 1C1G 被拒 `所选实例内存＜4G，无法稳定运行Windows`（未创建、未扣费）。
   修：Linux 分组优先、默认跳过 Windows，并本地预校验 Windows + 内存<4G
   （回归 `TestDefaultImageSkipsWindows`、`TestSelectionRefusesWindowsBelowFourGigabytes`）。
3. **重装把镜像 ID 的前导零丢了** → 平台给动作的是数字选项 207，供应商要 `0207`，一直答"当前镜像暂不支持"。
   修：`mirrorIDForOption` 还原四位（回归 `TestReinstallRestoresZeroPaddedMirrorID`）。

**注意两点运维事实**：
- 开通后若 30 秒内未收敛到 running，模块仍返回 `active`，实际状态由平台 lifecycle 同步追平；
- `pending` 期间 `pwd` 为空，可读密码在创建完成后才出现。

### 10.3 剩余验证（需另行授权）

- **续费实扣**：需充值到 ≥¥19 再授权一次 `renew`；
- **退货**：需上游商务为账号开通退货权限；开通后把 `instance.go` 的 `destroyVerified` 置 `true`，
  并在 `factory.go` 增加 `"destroy": "implemented"`。

### 10.4 能力位

`purchase` 已由真机验证改为 `implemented`；`renewal`、`destroy` 仍为 `pending_verification`。

## 十一、轮询与同步（无回调）

沿用平台既有入口，不新建定时任务：

| 层 | 触发 | 频率 | 入口 |
|---|---|---|---|
| 开通期 | `buy` 成功后模块内 6×5s 轮询 | 5 秒 | `procurement.go::waitForRunning` |
| 临期 | 到期前 72 小时 | 30 分钟 | `instance/service/product_lifecycle.go` |
| 常规 | 定时任务 | 2 小时 | `instance/service/admin_sync.go` |

规则：无 list 接口 → 只遍历本地 `upstream_instance_id` 非空的 kkidc 实例；状态只前进不回退（6/7 除外）；
单次失败不改状态，连续 3 次标"同步异常"，连续 10 次告警（沿用平台既有实现）。

### 11.1 上游**没有**实例列表接口（2026-11-29 实测）

- 官方文档 79 页中 5.4「实例相关接口」全部是单实例操作，没有列表页；
- 官方三个插件（`kky_ecs v1.3.3`、`kkyunecs v1.0.6`、`kky_ecs_tools v1.6`）合计 80 条路径里也没有实例列表；
- 实测 12 个候选路径（`instance/list|lists|all|index|query|page|info_list|instance_list|list_v10`、
  `account/instance_list` 等）**全部 HTTP 404**；`instance/info` 不带 id 返回 `10001 实例ID不能为空`。

因此本模块的对账口径是：

1. **只能按已知实例号查询**（`instance/info`、`disk/list`、`instance/data_disk_num`、`instance/monitor`、
   `traffic/used_sum`）；线路级只有 `region/inventory`（库存，不是机器）；
2. **开通响应丢失时无法自动查证**：平台标"待核对"，人工到上游面板核对，禁止重试
   （`ProcurementFailure{RequestWritten:true}` 的设计前提）；
3. **`client_token` 不能反查**：上游只做短暂判重、不留存，也没有按 token 查实例的接口；
4. 已知 id 时 `instance/info` 返回 404 / `10001` 即"机器已释放"的旁证，实例详情已覆盖，无需额外接口。

## 十二、测试

`internal/upstream/provider/kkidc/kkidc_test.go`：

- 签名（独立向量 `a614a042…`、顺序无关、0/空值不出现在 body）；
- AES（独立向量 `3f%2FOgHT…`、往返、错误密钥长度拒绝）；
- 密码规则、13 个状态码到平台 power 词的映射；
- 镜像 `exclude_line` 过滤；
- 配置解码：组合不存在/带宽越界/系统盘不合步长/数据盘太小/防护档位非法/镜像不在列表 → 全部拒绝；默认组合可用；
- 合成账单往返与非法标识；
- `Buy` 两种返回形状；不可用返回视为"结果未知"；
- httptest 契约测试：询价取原价、周期白名单、超 ceiling 不发送、`buy` 恰好一次、`client_token` 形态、
  密码以密文上行、余额不足归类 `insufficient_balance`、实例详情解密密码 + 能力位、监控序列映射、续费跳过倒挂周期。

全量：`go build ./...`（`GOOS=linux`）、`go vet ./internal/upstream/... ./internal/instance/...`、
`go test ./internal/upstream/... ./internal/instance/... ./internal/order/...`。

## 十三、可拆卸步骤

1. `AdapterModules` 把 kkidc 置 `sales_stopped`（新销售被拒，存量查询/续费正常）；
2. 处理依赖后置 `disabled`（所有 kkidc 调用拒绝，数据保留）；
3. 模块页 `uninstallable=true`（suppliers/products/hosts/pendingOrders 全为 0）；
4. 删除 `internal/upstream/provider/kkidc` 包、`factory.go` 里的注册块与 import；
5. `go build ./...`、`go vet` 通过；`grep -r "kkidc" internal --include=*.go` 在核心 package 无命中
   （`contracts/identity.go` 与 `instance/service/upstream_identity.go` 是通用能力，不含 kkidc 字样）；
6. 数据清理可选，不删历史订单/资金流水。

## 十四、已知缺口（二期）

- 实例升级（CPU/内存、带宽、防护、磁盘增扩）＝ `/api/v1/upgrade*`，含 `_check` 询价配套；
- 安全组（5.6.1–5.6.8）、快照（5.9/5.10）、VPC/ACL（5.7/5.8）、流量包与欠费（5.4.9/5.4.13）；
- 自定义镜像/共享镜像（`mirror_type=2/3`）：当前固定公共镜像；
- 一次购买多台（`buy_num>1`）：平台一单一台，不做；
- 24/36 个月等长周期：等平台周期词表扩展。

## 十五、上游待确认

1. `/api/v1/instance/refund` 是否为正式退货接口？是否有对账字段（退款单号）？
   → **接口存在**（2026-11-29 实测）：调用返回 `10001 权限不足，请联系商务开通`，需上游为账号开通权限；
     是否有对账字段仍未确认（权限不足时拿不到返回体）。
2. 余额不足时 `buy`/`renew` 的 code 与 msg 原文，以及是否产生任何实例记录？
3. `client_token` 判重窗口多久？有无**按 token / 订单号反查实例**的接口？
   → **实测无实例列表接口**（12 个候选路径全 404，见 11.1）。若要支持开通超时自动对账，
     需要向上游商务申请：实例列表（分页）+ 按 token/订单号反查实例。
4. `/api/v1/buy` 的镜像字段：文档要求 `mirror_id`（v1.3.3 起废弃 `system_id`），
   但官方插件仍在传 `system_id`。本模块按文档只传 `mirror_id`，**首次开通需重点确认**。
5. `protect=0` 的线路（香港混合型、香港超精品）在 `net_type=1` 下 `protect` 是否可以不传？
   → **已由 2026-11-29 只读验证回答：可以不传，line 6 询价通过（53.00）。**

## 十六、客户可见文案（品牌伪装）

**硬规则：客户能看到的地方不出现上游品牌、模块 ID、上游实例号前缀。**
客户面包括：商品名/描述、配置项名称与选项、镜像分组、周期标签、订单页与询价返回、
实例详情与动作返回、续费/开通失败的报错、续费账单号。

| 位置 | 处理 |
|---|---|
| 商品名 | 常量 `productBrand = "弹性云服务器"`，形如 `弹性云服务器 · 厦门BGP` |
| 报错文案 | 主体统一为"服务/系统"，只保留中性说明 + 可检索的数字错误码，例如"服务暂时无法完成该操作（错误码 10001）" |
| 上游自述短句 | `safeMessage` 消毒：出现品牌标记、URL、邮箱、"sign/token/secret/password" 词、32 位以上不透明串、超过 80 字，直接丢弃 |
| 续费账单号 | `rv:<base64url(实例号)>:<cycle>:<months>`，前缀与实例号都不带品牌 |
| 客户实例详情 | `DetailView.HideProcurement()` 一并清空 `upstreamInstanceId`（与 upstreamOrderId/invoiceId 同类，控制台不渲染该字段） |

**允许出现上游名称的位置**（运营排障需要）：后台 `AdapterModules` 的模块名/描述
（`对接快快云`）、供应商配置、接口文档、代码注释、`DefaultBaseURL` 常量、上游文档链接。
这些都不经客户 HTTP 响应。

**护栏测试**（`kkidc_test.go`）：

- `TestSourceLiteralsCarryNoSupplierBrand`：AST 扫描本包全部非测试字符串字面量，
  除 `DefaultBaseURL` 与品牌标记表自身外，出现 `快快` / `kkidc` / `kk-` 即失败；
- `TestCustomerVisibleCatalogueTextIsNeutral`：商品名、配置项、镜像分组、周期标签逐项断言；
- `TestCustomerVisibleErrorsAreNeutral`：批量购买、非法周期、缺凭据、不可映射主机号、
  空实例号、异地账单、不支持的动作、被关闭的销毁、合并开通等 9 类报错逐个断言；
- `TestUpstreamBrandInVendorMessageIsDropped`：上游返回含品牌的短句必须被丢弃而不是转述。
