# Responses 用量差异复核

按签名请求的 `usage_review_id` 关联 Codex2 与 New API 的已落库记录。仅处理启用本功能后两端留下关联号的流式 Responses 请求。两版服务未同时部署、访问日志关闭、请求在签名或落库前就结束等情形可能缺记录。工具不连接服务，不读取原始对话，不扣费、不退款、不重放请求。

从同一环境各取一份最小 JSONL 文件，每行一个 JSON 对象。时间段按两端实际落库时间选取，同一份输入可包含重叠区间。应在日志落库后复核，并为边界请求补前后窗口。不要合并不同部署的数据库主键空间。不要传完整请求日志、凭据、用户标识或正文。

```sh
go run ./cmd/usage-review -main main.jsonl -gateway gateway.jsonl > review.jsonl
```

程序只输出有差异的操作。相同来源相同记录号的重复导出只计一次。若同一记录号内容不同则中止。相同关联号下出现多次确认用量或多条消费记录时整组待核，不推测真实扣费次数。每条记录包含已确认回执数、消费行数和可用的两端收尾耗时。字段缺失与数字零分开判断。两份输入均无记录时返回错误，避免无数据误报为一致。

## 最小字段

- `id` 为服务记录的 64 位小写十六进制关联号。它按实例、来源、调用方、渠道和实际签名请求号分开，仅用于对账。
- `row_id` 是各自数据库内唯一的正整数日志主键。`input`、`output` 和 `cached` 分别是输入、输出和缓存读取 token，未报告的字段留 null。
- `usage_source`、`terminal` 是回执记录。`drain_start_ms`、`drain_end_ms` 只取收尾阶段。`settlement` 只在 New API 一侧填写，值来自管理员日志。
- `main_receipt_pending_at_gateway` 表示 main 记录到用量而网关待核。`gateway_error_only` 只看到错误行。`missing_main` 或 `missing_gateway` 应先确认时间窗和日志保留。`multiple_consume_rows` 和 `multiple_confirmed_receipts` 需要核实重试和消费去重。`usage_mismatch`、`terminal_mismatch`、`settlement_failed`、`incomplete_counts`、`unconfirmed` 和 `usage_pending` 均须保留现有账务状态，结合原日志复核。

## 只读导出示例

在各自数据库使用只读连接和绑定参数，以同一时区设置起止时间，含起点不含终点。输出模式为无列名、无额外转义的单列 JSON 文本。PostgreSQL 参数为时间戳，MySQL 参数为 Unix 秒。其他部署可用相同字段结构导出。

Codex2 PostgreSQL

```sql
WITH r AS (
 SELECT id, input_tokens, output_tokens, cached_tokens, cache_read_unreported,
        NULLIF(request_diagnostics,'')::jsonb AS d
 FROM usage_logs
 WHERE created_at >= $1 AND created_at < $2
   AND inbound_endpoint = '/v1/responses' AND stream
)
SELECT json_build_object(
 'id', d->>'usage_review_id', 'row_id', id,
 'terminal', d#>>'{upstream,stream_delivery,terminal_event}',
 'usage_source', d#>>'{upstream,stream_delivery,usage_source}',
 'drain_start_ms', d#>'{upstream,stream_delivery,cancel_observed_at_unix_ms}',
 'drain_end_ms', d#>'{upstream,stream_delivery,usage_drain_finished_at_unix_ms}',
 'input', input_tokens, 'output', output_tokens,
 'cached', CASE WHEN NOT cache_read_unreported THEN cached_tokens END)
FROM r WHERE d->>'usage_review_id' IS NOT NULL;
```

New API MySQL

```sql
SELECT JSON_OBJECT(
 'id', JSON_EXTRACT(j, '$.admin_info.usage_review_id'), 'row_id', id,
 'terminal', JSON_EXTRACT(j, '$.stream_status.delivery.terminal_event'),
 'usage_source', JSON_EXTRACT(j, '$.stream_status.delivery.usage_source'),
 'settlement', JSON_EXTRACT(j, '$.admin_info.usage_settlement'),
 'drain_start_ms', JSON_EXTRACT(j, '$.stream_status.delivery.usage_drain_started_at_unix_ms'),
 'drain_end_ms', JSON_EXTRACT(j, '$.stream_status.delivery.usage_drain_finished_at_unix_ms'),
 'input', prompt_tokens, 'output', completion_tokens,
 'cached', IF(JSON_EXTRACT(j, '$.cache_usage_unavailable') = TRUE, NULL, JSON_EXTRACT(j, '$.cache_tokens')))
FROM (
 SELECT id, prompt_tokens, completion_tokens, IF(JSON_VALID(other),other,'{}') AS j
 FROM logs WHERE created_at >= ? AND created_at < ? AND type IN (2,5)
) r WHERE JSON_EXTRACT(j,'$.admin_info.usage_review_id') IS NOT NULL;
```

同一请求的服务端写出成功不能证明客户端实际收到。`settled` 表示网关结算调用成功，包含有效零价请求。额度、倍率、工具价格和最终余额须查原有账务记录。
