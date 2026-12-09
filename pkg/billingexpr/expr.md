# Billing Expression System (billingexpr)

## Design Philosophy

**One expression, one truth.** A single expression string completely defines a model's billing logic — pricing, tier conditions, cache/image/audio differentiation, time-based discounts, request-aware multipliers — all in one line. No scattered configuration, no implicit rules, no magic numbers.

The expression is the billing contract between the administrator and the system. What you write is what gets executed. The system's job is to evaluate it faithfully, not to interpret it.

### Core Principles

1. **Expression is self-contained** — The expression string alone determines billing. No external ratio tables, no implicit completion multipliers, no hidden conversion factors. Given the same token counts and request context, the same expression always produces the same cost.

2. **Variables are opt-in** — `p` (prompt) and `c` (completion) are the base. Cache (`cr`, `cc`, `cc1h`), image (`img`), and audio (`ai`, `ao`) variables are optional. If omitted, those tokens are included in `p`/`c` and priced at their rate. The system automatically detects which variables the expression uses (via AST introspection) and adjusts token normalization accordingly.

3. **Prices are real prices** — Expression coefficients are actual $/1M tokens prices as published by providers. No ratio conversion, no `/2` convention. `p * 2.5` means $2.50 per 1M prompt tokens.

4. **Upstream-agnostic** — The expression doesn't need to know whether the upstream API is OpenAI-format (prompt_tokens includes cache) or Claude-format (input_tokens excludes cache). The system normalizes token counts before evaluation based on the upstream response format.

5. **Version-aware** — Expressions carry a version tag (`v1:`, default when omitted). The version controls the compile environment, token normalization, and quota conversion formula, enabling future evolution without breaking existing expressions.

---

## Expression Language

Powered by [expr-lang/expr](https://github.com/expr-lang/expr). Expressions are compiled, cached, and evaluated against a runtime environment.

### Token Variables

**输入侧变量：**

| 变量 | 含义 |
|------|------|
| `p` | 输入 token 数（**计价用**）。**自动排除**表达式中单独计价的子类别（见下方说明） |
| `len` | 输入上下文总长度（**条件判断用**）。不受自动排除影响，始终反映完整输入长度。非 Claude：等于原始 `prompt_tokens`；Claude：等于文本输入 + 缓存读取 + 缓存创建 |
| `cr` | 缓存命中（读取）token 数 |
| `cc` | 缓存创建 token 数（Claude 5分钟 TTL / 通用） |
| `cc1h` | 缓存创建 token 数 — 1小时 TTL（Claude 专用） |
| `img` | 图片输入 token 数 |
| `ai` | 音频输入 token 数 |

**输出侧变量：**

| 变量 | 含义 |
|------|------|
| `c` | 输出 token 数。**自动排除**表达式中单独计价的子类别（见下方说明） |
| `img_o` | 图片输出 token 数 |
| `ao` | 音频输出 token 数 |

### 渠道条件与模型广场

`channel_id` 是本次实际选中的渠道 ID，不是分组、渠道类型或客户端请求头/正文的同名字段。支持 `channel_id == 12`、`channel_id != 15`，可与 `len` 条件组合。此前未发布的 `group` 条件方案已替换，不提供分组条件。

例如仅对外接渠道 12 的长上下文使用加价档：

```text
channel_id == 12 && len > 272000
  ? tier("external_long", p * 10 + c * 45 + cr * 1)
  : tier("base", p * 5 + c * 30 + cr * 0.5)
```

渠道 ID、阈值和价格均为配置示例，不代表官方价格。其他渠道即使超过 372K，也会落入普通价兜底；原有分组倍率仍按原逻辑单独应用。可视化编辑器中将加价档放在前面，添加「渠道 ID == 12」与「完整输入长度 > 272000」，最后保留无条件的基础价格档。渠道改名不影响匹配；删除并重建渠道导致 ID 改变时需要更新条件。

切换渠道重试时，即使仍在同一分组且倍率相同，也重新计算预扣估算；发送到更高价格渠道前补足预留额度。预扣和重试从服务端路由上下文读取当前渠道，不读取尚未刷新的旧 `ChannelMeta`；结算使用本次冻结的渠道 ID 和实际 token。请求正文和请求头仍使用原始快照。管理员的表达式编辑、日志中的实际命中档位保持可用。

表达式使用渠道条件后，模型广场自动隐藏全部阶梯及渠道条件，只展示最后无条件兜底档的基础价格。`/api/pricing` 返回独立的公开展示表达式及 `hide_tiered_pricing` 标志，不返回完整渠道规则，也不修改缓存、管理员配置或实际计费表达式。列表、卡片、详情、分组价格表均使用此基础价格，不展示阶梯数量或阶梯列。原始模式中的复杂表达式如果无法安全提取基础价，隐藏规则并不显示推测价格；未使用渠道条件的原有阶梯继续正常展示。

未选中渠道时 `channel_id` 为 0，指定正整数 ID 的相等条件不命中。新能力不会自动修改已有模型价格，后台渠道测试同样使用实际测试渠道。模型广场的隐藏不改变日志接口及管理员价格同步接口的既有权限与审计行为。

隐藏仅针对渠道阶梯，不隐藏独立的请求条件乘数。例如 `(渠道阶梯表达式) * (param("service_tier") == "priority" ? 2 : 1)` 的公开展示表达式保留基础价格及 Priority 条件，页面继续显示 `service_tier = priority → 2x`。多个相乘的公开条件同样保留；外层乘数自身引用 `channel_id` 等无法安全公开的复杂情况仍不猜价、不泄露渠道规则。实际计费始终使用原始完整表达式。

#### `p` 和 `c` 的自动排除机制

`p` 和 `c` 是"兜底变量"——它们代表**所有没有被表达式单独定价的 token**。系统会根据表达式实际使用了哪些变量，自动从 `p` / `c` 中减去对应的子类别 token，避免重复计费。

**规则：如果表达式使用了某个子类别变量，对应的 token 就从 `p` 或 `c` 中扣除；如果没使用，那些 token 就留在 `p` 或 `c` 里按基础价格计费。**

> **重要：`len` 不受自动排除影响。** `len` 始终代表完整的输入上下文长度，不管表达式是否单独对缓存/图片/音频定价。因此**阶梯条件应使用 `len` 而非 `p`**，以避免缓存命中导致 `p` 降低而误判档位。

举例说明（假设上游返回的原始数据：prompt_tokens=1000，其中包含 200 cache read、100 image）：

| 表达式 | `p` 的值 | 说明 |
|--------|---------|------|
| `p * 3 + c * 15` | 1000 | 没用 `cr`/`img`，所以缓存和图片都包含在 `p` 里，全按 $3 计费 |
| `p * 3 + c * 15 + cr * 0.3` | 800 | 用了 `cr`，缓存 200 从 `p` 中扣除，按 $0.3 单独计费；图片仍在 `p` 里按 $3 计费 |
| `p * 3 + c * 15 + cr * 0.3 + img * 2` | 700 | 用了 `cr` 和 `img`，都从 `p` 中扣除，各自按自己的价格计费 |

输出侧同理（假设 completion_tokens=500，其中包含 100 audio output）：

| 表达式 | `c` 的值 | 说明 |
|--------|---------|------|
| `p * 3 + c * 15` | 500 | 没用 `ao`，音频输出包含在 `c` 里按 $15 计费 |
| `p * 3 + c * 15 + ao * 50` | 400 | 用了 `ao`，音频 100 从 `c` 中扣除按 $50 计费 |

> **注意：** 这个自动排除仅针对 GPT/OpenAI 格式的 API（prompt_tokens 包含所有子类别）。Claude 格式的 API（input_tokens 本身就只包含纯文本）不做任何减法。系统根据上游返回格式自动判断，表达式作者无需关心。

### Built-in Functions

| Function | Signature | Purpose |
|----------|-----------|---------|
| `tier` | `tier(name, value) → float64` | Records which pricing tier matched; must wrap the cost expression |
| `param` | `param(path) → any` | Reads a JSON path from the request body (uses gjson) |
| `header` | `header(key) → string` | Reads a request header value |
| `has` | `has(source, substr) → bool` | Substring check |
| `hour` | `hour(tz) → int` | Current hour in timezone (0-23) |
| `minute` | `minute(tz) → int` | Current minute (0-59) |
| `weekday` | `weekday(tz) → int` | Day of week (0=Sunday, 6=Saturday) |
| `month` | `month(tz) → int` | Month (1-12) |
| `day` | `day(tz) → int` | Day of month (1-31) |
| `cn_off_peak` | `cn_off_peak() → bool` | DeepSeek off-peak band in Beijing time, including Chinese public holidays |
| `max` | `max(a, b) → float64` | Math max |
| `min` | `min(a, b) → float64` | Math min |
| `abs` | `abs(x) → float64` | Absolute value |
| `ceil` | `ceil(x) → float64` | Ceiling |
| `floor` | `floor(x) → float64` | Floor |

### Expression Examples

#### 国内原币价格与 DeepSeek 峰谷价

原厂同步从 LLM Abacus 读取五家国内厂商的 `*PriceOrig` 人民币数值，models-cn 补充 DeepSeek 峰谷价；国外厂商继续使用 models.dev 的美元数值。数据源明确标注币种和每百万 token 单位，不使用汇率转换后的字段，也不在人民币源故障时回退国内模型美元价。同步只写入管理员选中的模型价格，不修改全局额度单位、余额展示或充值设置；现有配额转换公式保持不变。

`cn_off_peak()` 按 DeepSeek 官方规则在北京时间周一至周五（排除中国法定节假日）09:00–12:00、14:00–18:00 返回 false，其他时段返回 true；周六日即使是调休工作日也属于空闲时段。输入、输出、缓存均为同一折扣时，同步为基础价加原生请求规则，可在可视化编辑器的「时间 → 中国峰谷时段（含节假日）」中调整：

```text
(tier("base", p * 9 + c * 27 + cr * 0.3)) * (cn_off_peak() == true ? 0.5 : 1)
```

请求开始时间存入 `RequestInput.PricingTime` 和 `BillingSnapshot.PricingTime`。预扣、渠道重试和结算使用这一时间，`hour/minute/weekday/month/day` 也遵循该快照；不携带时间的独立表达式调用使用该次计算开始时的时间。

编辑器含 `cn_off_peak()` 的费用试算通过管理员接口 `/api/ratio_sync/pricing-time` 获取同一个后端函数的结果，每分钟刷新；浏览器不另行猜测节假日。数据加载期间显示加载状态，获取失败时不显示旧的估算费用，也不修改已保存的表达式或收费。试算包含请求规则倍率；小时、星期等原有时间条件也参与试算。各价格维度折扣不同时保留独立峰谷表达式，不以单一倍率近似。此前同步的独立峰谷表达式仍能使用；重新同步后才采用原生请求规则。

日历来自 [holiday-cn](https://github.com/NateScarlet/holiday-cn) 整理的国务院放假通知。内置 2026 年快照，使用期间每日尝试更新并预取次年，下载失败保留已验证缓存。新年份没有可用日历时，峰值时段计算明确失败，不默认按工作日计价；周末及明确的空闲时段仍可计算。下载有超时、大小限制和失败冷却期。价格源时区或时段结构不受支持时，不生成旧规则的表达式。复杂峰谷表达式使用原始表达式编辑器，打开配置不会重写价格。

```
# Simple flat pricing
tier("base", p * 2.5 + c * 15 + cr * 0.25)

# Multi-tier (Claude Sonnet style) — use len for tier conditions
len <= 200000
  ? tier("standard", p * 3 + c * 15 + cr * 0.3 + cc * 3.75 + cc1h * 6)
  : tier("long_context", p * 6 + c * 22.5 + cr * 0.6 + cc * 7.5 + cc1h * 12)

# Image model (no separate cache/audio pricing — those tokens stay in p/c)
tier("base", p * 2 + c * 8 + img * 2.5)

# Multimodal with audio
tier("base", p * 0.43 + c * 3.06 + img * 0.78 + ai * 3.81 + ao * 15.11)
```

### Request Rules (appended after `|||`)

Request-conditional multipliers are appended to the expression after a `|||` separator:

```
tier("base", p * 5 + c * 25)|||when(header("anthropic-beta") has "fast-mode") * 6
```

These are parsed and applied separately by the request rule system.

---

## Architecture

### Data Flow

```
Frontend Editor → Storage → Pre-consume → Settlement → Log Display
```

### 1. Frontend Editor

**File**: `web/src/pages/Setting/Ratio/components/TieredPricingEditor.jsx`

Two editing modes:
- **Visual mode**: Fill in prices per variable, conditions per tier. Generates expression via `generateExprFromVisualConfig()`.
- **Raw mode**: Edit the expression string directly. Includes preset templates for common models.

The editor outputs a billing expression string and an optional request rule expression string. These are combined via `combineBillingExpr(billingExpr, requestRuleExpr)` before storage.

### 2. Storage

**File**: `setting/billing_setting/tiered_billing.go`

Two option maps stored in the `options` DB table:
- `ModelBillingMode`: `{ "model-name": "tiered_expr" }` — activates tiered billing for a model
- `ModelBillingExpr`: `{ "model-name": "tier(\"base\", p * 2.5 + c * 15)" }` — the expression

On save, the expression is validated:
1. Compiled via `billingexpr.CompileFromCache()` — syntax check
2. Smoke-tested with sample token vectors — ensures non-negative results

### 3. Pre-consume (Quota Estimation)

**File**: `relay/helper/price.go` → `modelPriceHelperTiered()`

When a request arrives and the model uses `tiered_expr` billing:
1. Loads expression from `billing_setting.GetBillingExpr()`
2. Builds `RequestInput` (headers + body) for `param()` / `header()` functions
3. Runs the expression with locally estimated input tokens (`P` and `Len`) and zero output tokens (`C=0`). Client output limits do not affect the reservation. Disabling local token counting makes estimated input zero; cache-read/write estimates are zero.
4. Converts the result to quota and multiplies by `quota_setting.pre_consume_multiplier` (default 1, any finite positive decimal). The multiplier scales the reservation after evaluating context-length tiers and request conditions; it does not discount the final actual-usage charge. The snapshot freezes the multiplier for channel retries; group-only retries reuse the scaled reservation. Older snapshots with no multiplier use a factor of 1.
5. Creates `BillingSnapshot` and stores it on `RelayInfo`. Expression and request state stay frozen for settlement. An auto-group retry refreshes group-dependent fields from the selected group before the next upstream attempt. If a free initial group skipped pre-consume and the retry selects a paid group, the billing session is created before that attempt. If an existing session moves to a more expensive group, its reservation is raised to that group's estimate before sending; cheaper groups are refunded only after actual usage is settled.

Wallet trust bypass uses `quota_setting.trust_quota_usd` (default 10; 0 disables bypass), converted with the configured `QuotaPerUnit`. Both the wallet and any limited API token must exceed this threshold; the wallet must still cover the estimated reservation before bypass is considered. Subscriptions and asynchronous tasks do not use the bypass. Legacy ratio pricing reserves estimated input cost times the multiplier, without the old `PreConsumedQuota` floor or output estimate. Fixed per-request and task prices are unchanged. Existing `PreConsumedQuota` values are retained only for old option clients, and are never interpreted as a multiplier.

### 4. Settlement (Actual Billing)

**Files**: `service/tiered_settle.go`, `pkg/billingexpr/settle.go`

After the upstream response returns with actual token usage:

1. `BuildTieredTokenParams(usage, isClaudeUsageSemantic, usedVars)`:
   - Reads actual token counts from `dto.Usage`
   - For GPT-format APIs (prompt_tokens includes everything): subtracts sub-categories from P/C **only when** the expression uses their variables (detected via AST introspection of the compiled expression)
   - For Claude-format APIs (input_tokens is text-only): no adjustment needed

2. `TryTieredSettle(relayInfo, params)`:
   - Uses the captured `BillingSnapshot`, whose group-dependent fields have been refreshed from the final selected group
   - Re-runs the expression with actual token counts
   - Converts via `quotaConversion()` (version-dispatched)
   - Returns actual quota

### 5. Log Display

**Files**: `service/log_info_generate.go`, `web/src/helpers/render.jsx`

Backend: `InjectTieredBillingInfo()` adds `billing_mode`, `expr_b64` (base64 expression), and `matched_tier` to the log's `other` JSON.

Frontend: Detects `billing_mode === "tiered_expr"`, decodes `expr_b64`, parses tiers via shared `parseTiersFromExpr()`, and renders pricing breakdown.

日志详情仅显示 `matched_tier` 对应的实际计费档位，不显示未命中的档位；无法唯一确定档位时显示状态未知，不猜测兜底价格。此过滤仅改变日志展示，不修改计费表达式或模型广场的规则展示。

请求条件乘数在表达式执行过程中同步记录条件判断结果，结算通过 `request_rule_matches` 写入日志 `other`。每项包含规则表达式 `expression` 及布尔值 `matched`，不保存请求正文、请求头值，也不在展示时重算条件。新日志显示「已命中 / 未命中」；历史日志或结算失败而无记录时显示「未记录命中状态」，不能根据模型名称、最终倍率或当前时间推断历史命中。追踪不改变表达式的数值、短路行为和计费结果。

管理员日志额外保存 `other.admin_info.billing_request`，记录结算实际使用的请求快照来源、请求体是否可用、Content-Type 的媒体类型，以及顶层 `service_tier` 的存在状态和已知档位字符串原值。大小写、空格、空字符串、null 和缺失分别保留/标注；`serviceTier` 驼峰字段存在时另列，不能冒充 `service_tier`。任意非标准字符串仅标注脱敏，不记录提示词、工具、任意请求头或完整请求体。诊断在结算执行时冻结，日志展示时不读取后续被改写的请求，也不重新计算规则匹配结果。非管理员接口移除整个 `admin_info`；旧记录没有该诊断时不猜测用户原始值。

`param("service_tier") == "priority"` 在原始请求上的比较保持大小写敏感；仅传 `fast`、`Priority` 或 `serviceTier` 不算直接命中。渠道的字段过滤发生在出站副本上，不会删除已冻结的入站计费参数。对于已经按 Responses、Compact 或 Chat JSON DTO 解析成功的请求，即使 Content-Type 缺失或不标准也从原始缓存正文提取计费参数，并标记 `incoming_json_inferred`。其他未读取正文的非 JSON 路径继续标记 `content_type_not_json` / `unavailable`，不能解释为用户未传。

codex2api 档位回传（main 和 sever）：绑定目标和 API Key 必须匹配策略配置，而且本次出站请求必须带有匹配请求、渠道和用户 ID 的内部签名上下文。仅接受 HTTP 200 的有效 JSON 或成功/不完整终态 Responses SSE；失败事件、任意工具文本、未知版本和不一致元数据均不采纳。观察在协议转换前进行，不依赖模型日志开关、不改写客户端响应，重试时重新创建观察状态。单事件或 JSON 超过 2 MiB 时跳过回传观察，仍保留原始请求计费。

回传位于 Responses 的 `codex2api_billing`（SSE 为 `response.codex2api_billing`），版本为 1，包括执行档位 `service_tier`、依据 `source`、网关有效请求档位 `requested_service_tier`、上游实际档位 `actual_service_tier`、网关本地计费档位 `local_billing_service_tier`。缺少扩展字段时可读取同一可信目标标准响应中的 `service_tier`，供旧版本和 Chat 转换兼容使用。

结算仅使用原始请求执行现有表达式，不再根据 codex2api 回传档位补写 `service_tier`。原始请求精确包含 `service_tier: "priority"` 时，配置的 Priority 条件仍正常命中；未传、显式 default 或请求体不可用时，不因上游默认返回 priority/Fast 额外加价。回传的执行档位和网关本地计费档位均仅供诊断；预扣和结算保持同一请求口径，实际倍率继续由表达式决定。

管理员诊断保留原始 `service_tier`，并另记 `codex2api` 回传、`effective_service_tier` 和 `priority_match_source`（新记录仅 `request` / `none`）。历史记录中的 `codex2api` 来源保留展示，不篡改历史命中状态或账单。上游实际 priority、网关本地计费 default、用户未请求 Priority 可以同时成立；这些字段应分别展示，不能将默认执行档位解释为用户的加价请求。

---

## Key Design Decisions

### 手动同步 Fast 规则

模型价格页的「同步 Fast 规则」只处理勾选的 OpenAI 文本模型，按管理员固定策略生成 `service_tier == fast` 与 `priority` 各 2 倍、`ultrafast` 6 倍。这不是官方实时价格或促销价格同步，不读取 models.dev，不添加 Flex 或其他减速折扣。三个条件互斥，重复同步会替换已有简单加速规则，不叠乘。基础价、上下文阶梯及其他独立请求条件保留；已有 Flex 规则也保持原样。

按 token 定价转为表达式时使用服务端返回的有效输出倍率，保留缓存、图片、音频的已配置价格和零值。按次定价、未定价、非 OpenAI 模型及无法安全拆分的复合加速规则在预览中标明跳过；不猜价。后续同步官方价格也保留独立请求规则。保存前复查选中模型配置，通过现有原子价格保存接口写入，过期预览不覆盖新配置。

使用日志的模型名下展示已记录的请求档位；只有上游返回的默认 Fast 不作为用户请求档位。管理员优先使用原始请求诊断，普通用户或旧日志仅在存在明确命中的档位规则时展示，并标注来源为计费规则。缺少记录时不推测。不修改预扣或结算的原始请求快照规则。

### Token Normalization via AST Introspection

Different upstream APIs report `prompt_tokens` differently:
- **OpenAI/GPT**: `prompt_tokens` = total (text + cache + image + audio)
- **Claude**: `input_tokens` = text only (cache reported separately)

The system normalizes `p` to mean "tokens not separately priced" by subtracting sub-categories **only when the expression references them**. This is determined by walking the compiled AST to find `IdentifierNode` references — zero runtime cost after first compilation (cached).

Example: `p * 2.5 + c * 15 + cr * 0.25`
- Expression uses `cr` → cache read tokens subtracted from `p`
- Expression doesn't use `img` → image tokens stay in `p`, priced at $2.50

### `len` — Context Length Variable

`len` represents the total input context length, designed for **tier condition evaluation** (e.g. `len <= 200000 ? ...`). Unlike `p`, `len` is never reduced by sub-category exclusion.

**Computation rules:**
- **Non-Claude (GPT/OpenAI format)**: `len = prompt_tokens` (the raw total from the upstream response)
- **Claude format**: `len = input_tokens + cache_read_tokens + cache_creation_tokens` (since Claude's `input_tokens` is text-only, cache must be added back to reflect full context length)

This ensures that heavy cache usage doesn't cause the tier condition to incorrectly evaluate to a lower tier. For example, if a request has 300K total context but 250K is cached, `p` with cache subtracted would be only 50K (standard tier), while `len` correctly reports 300K (long-context tier).

### Quota Conversion

Expression coefficients are $/1M tokens. Conversion to internal quota:

```
quota = exprOutput / 1,000,000 * QuotaPerUnit * groupRatio
```

This matches the per-call billing pattern: `quota = modelPrice * QuotaPerUnit * groupRatio`.

### Expression Versioning

Expressions can carry a version prefix: `v1:tier(...)`. No prefix = v1.

Version controls:
- Compile environment (available variables and functions)
- Token normalization logic
- Quota conversion formula

This enables future evolution without breaking existing expressions.

---

## File Map

| Layer | Files |
|-------|-------|
| Expression engine | `pkg/billingexpr/compile.go`, `run.go`, `settle.go`, `round.go`, `types.go` |
| Storage | `setting/billing_setting/tiered_billing.go` |
| Pre-consume | `relay/helper/price.go`, `relay/helper/billing_expr_request.go` |
| Settlement | `service/tiered_settle.go`, `service/quota.go` |
| Log injection | `service/log_info_generate.go` |
| Frontend editor | `web/src/pages/Setting/Ratio/components/TieredPricingEditor.jsx` |
| Frontend display | `web/src/helpers/render.jsx`, `web/src/helpers/utils.jsx` |
| Model detail | `web/src/components/table/model-pricing/modal/components/DynamicPricingBreakdown.jsx` |
| Log display | `web/src/hooks/usage-logs/useUsageLogsData.jsx`, `web/src/components/table/usage-logs/UsageLogsColumnDefs.jsx` |

### Plugin task usage

A task plugin may declare numeric or enum fields in its usage schema. A task pricing expression reads the validated values with `u("field")`, for example `u("seconds") * 0.05` for a charge of USD 0.05 per second. The expression returns the price of one task in USD. The host applies the group ratio once. It saves the pricing expression and input usage at submission, then settles the difference using the completion usage returned by the producing plugin version.
