# VERA-Router

**VERA 的受管调用路由：模型供方协议编解码、P1 准入、dispatch/stop 与调用事实。**

开发期最小切片：只实现受管调用 v1 的 `start`/`lookup` 与开发用最小模型链，不是生产网关。

## Why this exists

Agent 不应该直连模型供方：预算、凭据、调用事实、停止语义都需要一个受控出口。Router 把「一次模型调用」变成 Router 自己拥有的受管调用——Agent 只拿 VERA 的 SSE 投影，不持有供方凭据，也不能绕过 `/chat/completions`。

## Quickstart

要求：Go 1.27.4、Git（Bash 环境）；PostgreSQL 可选（无 DSN 时用 SQLite bootstrap）。

```bash
bash scripts/check.sh   # gofmt / vet / test / build（PG 腿无 DSN 时显式 skip）

# 非 loopback 的 MCP HTTP/TLS 测试会绑定非 loopback IPv4（Windows 上可能触发防火墙弹窗），
# 直接 go test ./... 默认显式 SKIP；check.sh 通过 VERA_MCP_NONLOOPBACK=1 保留该覆盖。
# 需要单独运行时设置 VERA_MCP_NONLOOPBACK=1；不要给测试二进制做 OS 防火墙授权。

# 运行开发入口（loopback、显式 --dev-unauthenticated；默认 SQLite bootstrap）
go run ./cmd/vera-router-dev --dev-unauthenticated

# 用合成 Chat stub 验证编解码与开发接线（不是供方调用）
curl -sS -X POST http://127.0.0.1:8080/dev/synthetic/chat \
  -H 'Content-Type: application/json' \
  -d '{"model":"stub-synthetic","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"}}'
```

PostgreSQL 模式：

```bash
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:PORT/vera_router?sslmode=disable' \
  go run ./cmd/vera-router-maintain -migrate
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:PORT/vera_router?sslmode=disable' \
  go run ./cmd/vera-router-dev --dev-unauthenticated
```

## What it does

| 面 | 说明 |
|---|---|
| 受管调用 v1 | `start`（P1 准入，durable 一次）与 `lookup`（按调用身份查原） |
| 模型供方协议 | Chat Completions 编解码（`internal/deepseek`），不新增第二协议 |
| thinking / effort | 显式 `thinking.type`（默认 disabled）与 `reasoning_effort`（仅 enabled 时接受 low/high/max）；内部 `reasoning.delta` 投影与 usage 细分；不声明供方 server tools |
| 开发模型链 | 固定本机配置下直连供方的最小链（`internal/modelchain`），配置不全时 dispatch 前拒绝 |
| 开发 stub | `POST /dev/synthetic/chat` 返回明确标注的合成响应，证明 codec/wiring 能对上 |
| 持久化 | PostgreSQL（pgx v5）为主；无 DSN 时 SQLite bootstrap |
| MCP gateway (default off) | `mcp` package: protocol revision `2026-07-28` over stdio child processes and Streamable HTTP/TLS; tools surface only; neutral contracts; disabled unless `Config.Enabled` is set |

## Stream failure classification

- 读取供方 SSE 响应体时发生的底层 read/transport/context 错误是**传输读取失败，不是供方 payload 格式错误**：`deepseek` 以 `ErrStreamRead` 保留底层 cause（`errors.Is` 可识别 `context.Canceled`/`context.DeadlineExceeded`），Router 将其映射为 `call.failed` + `error.code=provider_transport_error`（`Message` 仍为有界 `providerMessage`，cost 仍为 `unknown`）。响应头返回前的传输错误（请求构建失败，或建立连接/等待响应头之前的失败，仍命中 `ErrProviderTransport`）同样映射为 `provider_transport_error`；若其同时包装 `context.Canceled`/`context.DeadlineExceeded`，按下一项的优先分类处理，而不是归为 `provider_transport_error`。
- `context.Canceled` 仍映射为 `call.interrupted`（`reason=request_canceled`、`error.code=canceled`），`context.DeadlineExceeded` 映射为 `call.failed`（`deadline_exceeded`）；`provider_error` 保留给供方自报失败：非 200 HTTP 状态（含 400/401/429/5xx）、非 SSE 的响应 Content-Type，以及供方错误 envelope（`deepseek.ErrProvider`）。真正畸形的 SSE/JSON、不支持的取值、不完整/截断的 payload 以及既有越界限制仍是 `decode_error`（超长 SSE 行的 `bufio.ErrTooLong` 仍为 `ErrMalformed`）。未完成流的既有 `stream_truncated`/`stream_incomplete` 语义不变。
- `provider_transport_error` 是既有 `call.failed.error.code` 封闭词表的新取值：不新增 JSON 字段，不新增持久化字段，`providerMessage` 的有界单行语义不变；分类只依据错误身份（`errors.Is`），不读取 message 文本。Router 与 Agent 的 pin 应一起升级以识别新取值；不认识该取值的消费方必须按未知供方失败 fail-closed 处理，不得把它当作可重试类别。
- 这些路径由确定性测试与本地 loopback `httptest` 覆盖，不调用真实供方；不声称已在真实供方环境复现。

## Thinking and effort

- 请求必须由受信调用方显式携带 `thinking.type`（缺失在 codec 与准入两侧都拒绝，不依赖供方默认）；`disabled` 不带 `reasoning_effort`，并拒绝任何 assistant `reasoning_content` 原始键存在（包括显式空串）；`enabled` 必须带 `low`/`high`/`max` 之一。其他值（含 `none`、`medium`、`ultra`、`minimal`、`xhigh` 及未知别名）在本地拒绝，不依赖供方宽容。`deepseek_web_search` / `deepseek_read_url` 等服务端工具类型在本地拒绝，不声明自动联网。请求白名单只扩展 `reasoning_effort` 与 assistant `reasoning_content`；响应侧非流式 `tool_calls[].index` 仅用于响应解码与流/非流一致投影，请求历史携带 `index` 会在 `Request.Validate` 本地拒绝。
- `VERA_ROUTER_DEEPSEEK_THINKING` 为受信能力闸：缺省或 `disabled` 只接受显式 disabled 请求；`enabled` 允许带合法 effort 的 enabled 请求，同时仍接受显式 disabled 的辅助调用（如 title/summary）。具体 effort 由受信调用方在请求字节中携带，Router 只校验不改写。
- **显式投影版本协商**：dispatch 请求头 `X-VERA-Projection-Version` 缺省或 `1` 得到原 v1 事件形状（字节/事件类型不变，旧 Agent 严格解码器仍可消费 disabled 默认路径）；只有带 `2` 的调用才得到 `version:2` 的新信封。未知版本以 HTTP 422 `unsupported_contract` 本地拒绝（零上游发送）。enabled 思考请求必须使用 v2，否则本地拒绝，避免丢失 reasoning。
- v2 内部投影（仅 Router→Agent，不新增公开 Client 事件）：
  - enabled 时新增 `reasoning.delta`（`delta` 为原始推理片段）并在 `call.completed` 携带最终 `reasoning_content` 指针：`nil` 表示供方未返回该键，非 nil 指向 `""` 表示供方显式返回空串（存在位不再丢失）；Agent 对应 `reasoning_state`/`ReasoningPresent` 语义。disabled 下即使供方返回 reasoning 也不投影、不落日志。
  - enabled 且未完成时也保留已观测事实：`finish_reason=aborted` / `insufficient_system_resource` 投影为 `call.interrupted`（`reason` 与 `finish_reason` 为原值，不是 completed/decode_error）；若供方已上报 usage/model 身份，v2 的 interrupted 事件携带 `usage`、`local_price_estimate`、`requested_model`、`served_model`、`system_fingerprint`，可计算估算时 `knowledge.cost=pending`，否则 `unknown`；不投影部分 reasoning_content。未知其他 finish_reason 仍为 `decode_error`；HTTP 400 仍为 `provider_error`。
  - usage 的所有计数均为 `*int64` 且 `omitempty`：缺失=unknown（绝不写 0），显式 0 保留；`completion_tokens_details.reasoning_tokens` / `completion_tokens_details.safety_tokens`、`prompt_cache_hit_tokens`、`prompt_cache_miss_tokens`、`prompt_tokens_details.cached_tokens` 保留存在位。`prompt_tokens_details` 与 `completion_tokens_details` 内的未建模 vendor token 键（如供方新增的 breakdown 计数）被容忍且不产生 diagnostics，已知计数与归一化语义不变；`usage` 顶层的未建模键仍严格 fail-closed。`usage:{}` 或 prompt/completion 缺失时不生成估算（`local_price_estimate` 省略，`cost=unknown`）；`reasoning_tokens`/`safety_tokens` 只是 completion breakdown，不重复相加。
  - `call.completed` 携带 `requested_model`、`served_model`、`system_fingerprint`（供方提供时）。
- **未知字段的 fail-closed 取舍（C2）**：已明确建模的字段（含非流式 `tool_calls[].index`）正常解码；任何非 null 的未建模响应/SSE 字段不会被静默丢弃或当成功——Router 以 `call.failed` + `error.code=unsupported_response_field` 结束调用（v1 仅保留原字段形状的 code/message，不带新字段；v2 另带 `diagnostics`）。`diagnostics` 是有界元数据数组 `[{path,length,sha256}]`（最多 16 条、path ≤256 字节；非标识符键名按 JSON 字符串转义为 `$["key"]`，绝不包含原文或原文摘要以外的内容，也不进日志）。`annotations` / `server_tool_calls` / `usage.server_tool_use` 等服务端工具响应字段同属未建模字段，因此 fail-closed 且从不执行；未知 null 字段（如真实供方的 `logprobs:null`）不携带语义，忽略。例外仅限 usage 的 token-breakdown 细节对象（`prompt_tokens_details` / `completion_tokens_details`）：其内未建模的 vendor 计数键被容忍而不触发 `unsupported_response_field`；`usage` 顶层未知键与响应其他层级仍严格 fail-closed。代价是除该 details 例外外，供方新增任何非空字段都需要显式建模后才能恢复成功；这是为不静默丢语义而有意选择的 fail-closed。
- **版本/兼容与升级**：旧 Agent（v1 严格解码器）继续走无头/`1` 的 v1 默认 disabled 路径；新 Agent 必须发送 `X-VERA-Projection-Version: 2` 并接受 `version:2` 信封及上述新增字段/事件，旧 Agent 不应直接消费 v2。Router 与 Agent 的新协议 pin 应在**同一批**升级并一起验证（先部署支持 v2 的 Router 不会改变旧 Agent 默认路径；新 Agent 依赖同批 Router 提供 v2；不允许只升一侧却宣称新能力生效）。
- **分层闸门**：Router 校验显式 thinking/effort 合法面、disabled 下拒绝任何 reasoning_content 键存在（含空串）并保留响应存在位；enabled+tools 历史中缺失/空串/非本 run 供方来源 reasoning 的完整性/来源闸门最终在 Agent 本地（Agent 映射为 `reasoning_state` present/absent/disabled/legacy 后持久化并校验），Router 不替代该来源校验。

## MCP gateway module (`mcp`, disabled by default)

`mcp.Module` implements `contracts.MCPGateway` from VERA-Core. It is the single MCP gateway for the router side and is disabled unless `mcp.Config.Enabled` is true (the dev entry point exposes `--mcp=off|on`, default `off`); a disabled module refuses every request with `refused/module_disabled` and the existing router surfaces are unchanged.

- **Protocol**: pinned revision `2026-07-28` (modern per-request `_meta` metadata; no legacy `initialize` handshake). `Discover` calls `server/discover` (must advertise the pinned version and the `tools` capability) then paginates `tools/list` (opaque `nextCursor`); `Call` sends `tools/call` with `_meta`, returns the raw tool result plus `isError`, and refuses `input_required` results as `unsupported_capability`. HTTP POSTs carry `MCP-Protocol-Version: 2026-07-28`, `Accept: application/json, text/event-stream` and a static bearer `Authorization` header.
- **Transports**: stdio child process with an empty inherited environment plus a fixed minimal system whitelist and only the declared credential environment mappings (`<env-name> -> credential_ref`); missing declared credentials refuse before spawn. Streamable HTTP requires `https` (loopback plaintext only with the explicit `AllowLoopbackPlaintext` development opt-in), verifies TLS against system roots or injected `TLSRootCAs`, and refuses redirects (`CheckRedirect` disabled).
- **Routing constraints**: HTTP targets are eligible only when the endpoint's exact canonical origin is present in `MCPRoutingConstraints.ApprovedOrigins`; otherwise the request is refused with `endpoint_not_approved` before any network exchange.
- **Credentials**: only non-secret credential references live in configuration; the `SecretResolver` value is injected on the router side and never appears in responses, results, errors or logs.
- **Frozen limits/defaults** (contracts, pinned by tests): message/frame/body 4 MiB, tools 1024, pages 64, tool name 64 bytes, description 16 KiB, schema 256 KiB, instructions 64 KiB, concurrent gateway operations 8 (calls and discoveries), call timeout 1000..120000 ms default 30000 ms, bounded strict JSON-RPC parsing, no automatic retry (timeout/disconnect/unconfirmable results return `unknown`).
- **Residual risks / non-goals**: network-level egress enforcement, proxy overrides and redirect/OS isolation are out of scope (caller constraints + TLS verification only); a stdio server's own outbound network is not isolated by the router; non-`tools` capabilities (resources/prompts/sampling/elicitation/roots/logging/subscriptions/completions) and OAuth 2.1 are refused or not exposed; real third-party MCP servers are out of scope.

## Limits and non-goals

- **Deliberately partial, non-security slice**：不存 subject/scope，不算 keyed request fingerprint，不做所有权/存在性裁剪；P1 回执只证明「Router durable 地准入了一次逻辑调用」，不是「供方已执行」或成本事实。
- 未实现：cursor/ack、成本结算、预算、generation control、durable dispatch/terminal 事实。
- 开发入口按固定 `dev:local` 主体认证，仅 loopback；生产认证/授权生命周期不在本仓。
- 不宣称对任意不可信代码/流量安全。

## Layout

```text
cmd/
  vera-router-dev/      # 开发 HTTP 入口（loopback、显式 dev 开关）
  vera-router-maintain/ # schema 迁移/检查
mcp/                    # MCP gateway module (protocol 2026-07-28, default off)
internal/
  admission/            # 受管调用 start/lookup 与 store seam
  deepseek/             # Chat Completions 编解码
  modelchain/           # 开发用最小真实模型链
  devstub/              # 合成 Chat 响应
  pgstore/ sqlitestore/ # 两后端持久化
```

## Documentation

- [AGENTS.md](AGENTS.md)：门禁、依赖与实现边界

## License

Code: Apache-2.0（见 [LICENSE](LICENSE)）。
