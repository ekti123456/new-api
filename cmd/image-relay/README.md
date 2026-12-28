# 本机图片复用适配器

让使用自定义 Responses API 地址的客户端在同一个会话内复用已确认的内联图片。客户端仍向本机发送正常 JSON。适配器只把确认过的历史图片替换为短引用。网关不支持时继续使用完整 JSON。

## 使用

在 New API 仓库根目录构建，在客户端所在的机器上运行。把示例中的 `https://gateway.example` 换成自己信任的 New API 根地址，省略 `/v1` 及其后的路径。

```sh
go build -trimpath -o image-relay ./cmd/image-relay
./image-relay -origin https://gateway.example
```

在客户端现有的自定义 API 提供方中把请求基址临时换成 `http://127.0.0.1:18470/v1`。沿用原来的 API 令牌，不把令牌放在命令行或 URL 里。端口被占用时可传入 `-port 18471` 并同步修改基址。请只在自己控制的本机上使用。先恢复原来的 HTTPS 基址，再退出进程。

## 范围

- 仅绑定 IPv4 回环地址，校验本机 Host 和访问来源。目标是启动时给出的单个 HTTPS 源站。不会跟随上游重定向，也不会从系统读取代理地址。
- 只允许 `POST /v1/responses`、`POST /v1/responses/compact`、`POST /v1/files`、`DELETE /v1/files/:id`（含 `/files` 别名）、`GET /v1/models` 和 `GET /v1/responses` 的 WebSocket 升级。请求必须携带正常的 Bearer 认证。浏览器跨站请求、其他接口和 Cookie 不会被转发。
- 只对有明确长度、无额外 Content-Encoding、大小在 4 KiB 到 48 MiB 之间的 Responses POST 尝试复用，同时最多缓冲两个请求。其余合法请求按原方式转发。文件上传保留原 multipart 边界并流式转发，不使用图片引用。WS 目前沿用原生续接，客户端到网关这段不会改写 WS 帧。
- 需要明确的 `Session-Id`、`Session_id` 或 `Thread-Id`。进程内最多保存 8,192 条图片摘要和随机回执，15 分钟有效。停止进程即丢弃这些信息。适配器不缓存图片原件、不保存密钥、不记录请求和响应正文。
- 保留现有请求 ID、会话、审批和模型设置。第一张图片仍须正常上传，首次成功确认后才可复用。

## 验证

连续发两次同会话、同令牌、含相同图片的请求。在 New API 超级管理员的「API 正文流量 → 图片优化」查看「上传复用节省」。切换令牌或会话后首次应再次上传完整图片。

Go 客户端可直接给自己的 HTTP 客户端配置 `imagewire.Transport{Origin: origin, Sender: imagewire.NewSender(8192, imagewire.Lifetime)}`。使用保留 `GetBody` 的请求体，复用同一个发送端。详见[两段复用与监控](../../docs/responses-image-reuse.md)。
