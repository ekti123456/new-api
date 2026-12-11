# Codex2API 安装实例封禁管理

入口为 **设置 → 运营设置 → Codex2API 审计 → 设备封禁管理**。仅 root 可以查询和解除限制。

NewAPI 验证 Codex2API 的 CYB 决定后按用户累计违规。达到阈值时，对触发本次决定的 Codex 安装 UUID 建立有期限的封禁。相同安装 ID 在不同账号、网络或 API Token 下均命中。独立的账号禁用开关、管理员豁免、时间窗口和决定去重继续生效。

网关从入站请求的 `X-Codex-Installation-Id`、客户端元数据和 turn metadata 读取 UUID。缺失、非法或互相冲突的 ID 会留下空设备归属，仍累计有效违规和执行账号处罚。Responses HTTP 请求和已连接 WebSocket 的每个 `response.create` 均在转发前检查。网页会话继续检查账号状态。

设备封禁使用独立的数据库表。历史 IP 封禁和审计记录留存，升级后的实例停止用它们判罚。已有配置沿用 `Codex2APIPolicySecret.ip_block_enabled` 和环境变量 `CODEX2API_POLICY_IP_BLOCK_ENABLED`。关闭此开关会暂停设备拦截，重新开启后未到期、未解除的设备封禁继续生效。滚动升级期间旧版本实例仍执行旧规则。

管理页可按安装 ID、用户和状态查询。单独解封设备时核对决定 ID；恢复策略禁用账号或重置累计时还会核对状态版本与认证版本。所有解封均记录操作者和原因。过期确认会返回 409。临时登录限流仍按 IP 执行，设备详情中的限流状态对应触发该封禁的请求 IP。

管理接口位于 `/api/option/codex2api-policy`，需要 root 鉴权。

- `GET /device-blocks?installation_id=&user_id=&status=active&page=1`
- `GET /restrictions?installation_id=&user_id=`，至少提供一项
- `POST /release`，传入 `user_id`、`devices[{installation_id,decision_id}]`、`restore_account`、`reset_strikes` 和 `reason`；修改账号或累计还需 `state_revision` 和 `user_auth_version`
