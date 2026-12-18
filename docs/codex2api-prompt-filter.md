# Codex2API Prompt 检查联动

NewAPI 可以只向明确绑定的 Codex2API 上游发送签名身份与策略元数据。出站请求体完成模型映射、参数覆盖等处理后再计算 SHA-256，因此 Codex2API 验证的是实际收到的请求体。

## 推荐配置

先在 Codex2API 的 Prompt Filter 管理页中，为 NewAPI 渠道实际使用的 Codex2API API Key 创建绑定。两端必须使用相同的 `platform_id` 和绑定密钥；密钥至少 32 个字符。

NewAPI 环境变量：

```env
CODEX2API_POLICY_ENABLED=true
CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED=true
CODEX2API_POLICY_BINDINGS=[{"platform_id":"primary-newapi","target":"http://127.0.0.1:18095","codex_key_fingerprint":"<Codex2API API Key 的 SHA-256 小写十六进制值>","secret":"<与 Codex2API 绑定完全相同的密钥>","enabled":true}]
CODEX2API_POLICY_AUDIT_ENABLED=true
CODEX2API_POLICY_STRIKE_ENABLED=false
CODEX2API_POLICY_ACCOUNT_BAN_ENABLED=false
CODEX2API_POLICY_IP_BLOCK_ENABLED=false
CODEX2API_POLICY_BAN_AFTER=2
CODEX2API_POLICY_WINDOW_SECONDS=604800
```

每个绑定同时校验目标地址和 Codex2API API Key 指纹。原始 API Key 不写入绑定配置。`target` 可以是主机根地址或带路径前缀的地址；路径匹配遵守分段边界，例如 `/v1` 不会匹配 `/v10`。

PowerShell 计算 Key 指纹示例：

```powershell
$key = '<Codex2API API Key>'
$bytes = [Text.Encoding]::UTF8.GetBytes($key.Trim())
$sha256 = [Security.Cryptography.SHA256]::Create()
try { ([BitConverter]::ToString($sha256.ComputeHash($bytes))).Replace('-', '').ToLowerInvariant() } finally { $sha256.Dispose() }
```

Codex2API 的 Prompt Filter 总开关、运行模式与绑定的 `require_signed_identity` 仍需在 Codex2API 侧按部署策略配置。NewAPI 发送的 `mode`、`profile` 只是已签名审计元数据，不覆盖 Codex2API 的全局 GuardPipeline 策略。

## 新用户观察期和 CYB 审查

在 NewAPI 的「系统设置 → 运维 → Codex2API 审计」中设置「新用户审查天数」。默认 7 天，填 0 只关闭新人自动审查。保存后按每个账号的注册时间重新计算，包含升级前注册的账号。一天按 24 小时计算，修改天数不会重新开始计时。注册时间缺失的历史账号不进入观察期。

「用户 → CYB 审查」显示每个账号当前的「NewAPI 请求过滤」和「Codex2 加强审查」状态。Root 可以分别调整普通用户的两项设置，管理员和已删除账号的开关只读。

- 观察期内，两项默认开启，界面显示剩余天数。到期后如果没有真实 CYB 记录，两项自动关闭。
- NewAPI 验证首次上游 CYB 拦截决定后，显示首次时间，两项默认持续开启。升级时保留历史记录和原有选择。
- 手动选择优先于自动规则。变更天数、到期、首次和后续 CYB 都不会覆盖手动选项。点击对应开关旁的回转箭头可单独恢复自动判断。

观察期和手动开关不会产生 CYB 记录，也不会改变违规累计窗口、封号或设备限制。实际执行范围取决于以下两端设置。

1. 先升级 Codex2，再升级 NewAPI。在 NewAPI 的「请求过滤」插件实例中启用「仅对开启 CYB 请求过滤的用户生效」。其他实例继续使用各自原有范围。
2. 在 Codex2 的 Prompt 检查高级设置开启「独立设置本地和辅助审查范围」。本地请求规则和辅助高置信拦截各自可选「关闭」「全部请求」或「按 NewAPI 用户开关」。第三项读取同一个已签名的「Codex2 加强审查」状态；本地模式、全局执行上限、外部模型复核仍分别生效。
3. 两端升级后建立的 Responses WebSocket 使用协商的逐帧签名；切换用户开关后，同一连接的下一次创建请求即可读取新状态。升级前建立的连接需重连。旧版或未绑定流量缺少已验证状态时，「按 NewAPI 用户开关」沿用原有本地或辅助策略。

## 管理员保留上游来源文字

向匹配签名绑定的 codex2api 渠道发起请求时，NewAPI 根据服务端认证的令牌所属用户身份，自动为启用状态的管理员和 Root 用户在策略元数据中加入 `preserve_upstream_source: true`。普通用户不发送该字段。无需在 Codex 客户端加配置，也不信任客户端自报角色、请求头或正文中的同名开关。

配套 codex2api 验签后，保留模型回答、代码块、链接和工具参数中的 BPS 来源文字及地址，避免网关把技术说明或待执行代码里的地址改写成 Codex 地址；账号凭据、会话身份映射和公开错误过滤仍按原策略处理。两端均需更新；已有 WebSocket 长连接需要重新连接。未配置签名绑定、签名无效或仍使用旧版接收端时，不获得此豁免。

## Codex 独立搜索接口

`/v1/alpha/search` 是 Codex 独立搜索请求。除了原有 NewAPI、Sub2API、Codex 和 AdvancedCustom 渠道，普通 OpenAI 渠道在其最终请求地址和当前 Key 命中已启用的 Codex2API 策略绑定时也允许转发。路径前缀绑定检查使用 Base URL 拼接请求路径后的地址，因此绑定到 `/v1` 时也能正确识别。绑定沿用本页配置，不根据域名包含 `codex`、客户端请求头或分组名称猜测提供商。

NewAPI 保留原始搜索正文及未知字段，仅按已有规则处理模型映射和参数覆盖；身份签名针对最终出站正文生成。URL 路径、认证、会话头、上游错误处理及成功后的搜索工具计费继续走原有链路。

旧版的 `channel does not support /v1/alpha/search` 是 NewAPI 渠道类型检查在发出请求前产生的错误，不是 codex2api 返回。更新后若仍出现此错误，应检查实际选中渠道的类型、Base URL、Key 与绑定是否匹配，以及 `CODEX2API_POLICY_ENABLED`、`CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED` 是否启用。没有有效绑定的普通 OpenAI 渠道仍然拒绝该接口，并保留原有换渠道重试行为；不为所有 OpenAI 提供商统一开放此私有接口。

不要为了使用 codex2api 的 API Key 而把渠道类型改成 Codex：Codex 类型用于直接连接原生账号，其凭据格式与 codex2api 网关 Key 不同。Custom 渠道的 URL 语义也不同，本次不自动放行。

## 违规决策联动

Codex2API 拒绝 Prompt 后会返回 `policy-decision-v1` HMAC 签名决策。NewAPI 仅接受 Request ID 与当前签名请求一致、且能用该目标和 Key 绑定密钥完成验签的决策。验签成功后会停止渠道重试，防止通过切换上游绕过 Prompt 检查，并只保存规则版本与 Prompt 证据的 SHA-256，不保存 Prompt 原文。

- `CODEX2API_POLICY_AUDIT_ENABLED`：保存已验签决策，默认 `true`。
- `CODEX2API_POLICY_STRIKE_ENABLED`：在时间窗口内累计可处罚决策，默认 `false`。
- `CODEX2API_POLICY_ACCOUNT_BAN_ENABLED`：达到阈值后禁用普通用户账号，默认 `false`。
- `CODEX2API_POLICY_IP_BLOCK_ENABLED`：达到阈值后临时限制来源 IP，默认 `false`。
- `CODEX2API_POLICY_BAN_AFTER`：时间窗口内触发处罚所需次数，默认 `2`。
- `CODEX2API_POLICY_WINDOW_SECONDS`：CYB 累计窗口及 IP 限制时长，默认 `604800` 秒（7 天）。

账号或 IP 处罚必须同时显式启用 `CODEX2API_POLICY_STRIKE_ENABLED=true`。管理员和 Root 用户只记录审计，不累计处罚。普通 HTTP、表单请求、WebSocket 握手失败以及 WebSocket 建连后的逐事件违规决策均支持验签；逐事件还会额外验证 `policy-event-v1` 签名。Decision ID 具有数据库唯一约束，用于防止重放导致重复累计。

## 请求协议

身份签名原文为：

```text
v1\n<timestamp>\n<request_id>\n<user_id>\n<client_ip>\n<http_method>\n<request_path>\n<body_sha256>
```

使用绑定密钥计算 HMAC-SHA256，并发送：

```text
X-NewAPI-User-ID
X-NewAPI-Client-IP
X-NewAPI-Request-ID
X-NewAPI-Timestamp
X-NewAPI-Method
X-NewAPI-Path
X-NewAPI-Body-SHA256
X-NewAPI-Signature-Version: 1
X-NewAPI-Signature
X-NewAPI-Policy-Meta
X-NewAPI-Policy-Meta-Signature
```

`X-NewAPI-Policy-Meta` 是无填充 Base64URL JSON。其独立签名原文为：

```text
policy-meta-v1\n<request_id>\n<body_sha256>\n<base64url_meta>
```

NewAPI 会先删除客户端透传或渠道 Header Override 中的全部同名头，再写入服务端生成的值。未命中目标和 Key 双重绑定时不会发送身份头。

## 旧配置兼容

为兼容早期部署，也支持：

```env
CODEX2API_POLICY_ENABLED=true
CODEX2API_POLICY_TARGETS=http://127.0.0.1:18095
CODEX2API_POLICY_SECRET=<至少 32 个字符>
CODEX2API_POLICY_PLATFORM_ID=newapi
```

旧配置只有目标隔离，没有逐 Key 隔离，建议迁移到 `CODEX2API_POLICY_BINDINGS`。当前 Codex2API 已采用逐 API Key 绑定；使用旧配置时，也必须在 Codex2API 管理页为实际 API Key 创建相同 platform 与 secret 的绑定。旧版 `PROMPT_FILTER_NEWAPI_SECRET` 不能替代当前逐 Key 绑定。
