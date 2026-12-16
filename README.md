# VERA-Router

**VERA 的受管调用路由：模型供方协议编解码、P1 准入、dispatch/stop 与调用事实。**

开发期最小切片：只实现受管调用 v1 的 `start`/`lookup` 与开发用最小模型链，不是生产网关。

## Why this exists

Agent 不应该直连模型供方：预算、凭据、调用事实、停止语义都需要一个受控出口。Router 把「一次模型调用」变成 Router 自己拥有的受管调用——Agent 只拿 VERA 的 SSE 投影，不持有供方凭据，也不能绕过 `/chat/completions`。

## Quickstart

要求：Go 1.27.4、Git（Bash 环境）；PostgreSQL 可选（无 DSN 时用 SQLite bootstrap）。

```bash
bash scripts/check.sh   # gofmt / vet / test / build（PG 腿无 DSN 时显式 skip）

# 运行开发入口（loopback、显式 --dev-unauthenticated；默认 SQLite bootstrap）
go run ./cmd/vera-router-dev --dev-unauthenticated

# 用合成 Chat stub 验证编解码与开发接线（不是供方调用）
curl -sS -X POST http://127.0.0.1:8080/dev/synthetic/chat \
  -H 'Content-Type: application/json' \
  -d '{"model":"stub-synthetic","messages":[{"role":"user","content":"hi"}]}'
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

## Thinking and effort

- 请求仍由受信调用方构造并携带 `thinking.type`；`disabled` 不带 `reasoning_effort`，`enabled` 必须带 `low`/`high`/`max` 之一。其他值（含 `none`、`medium`、`ultra`、`minimal`、`xhigh` 及未知别名）在本地拒绝，不依赖供方宽容。`deepseek_web_search` / `deepseek_read_url` 等服务端工具类型在本地拒绝，不声明自动联网。
- `VERA_ROUTER_DEEPSEEK_THINKING` 为受信能力闸：缺省或 `disabled` 只接受显式 disabled 请求；`enabled` 允许带合法 effort 的 enabled 请求，同时仍接受显式 disabled 的辅助调用（如 title/summary）。具体 effort 由受信调用方在请求字节中携带，Router 只校验不改写。
- Router→Agent 的内部投影只在 enabled 时新增 `reasoning.delta`（`delta` 为原始推理片段）并在 `call.completed` 携带最终 `reasoning_content`；`call.completed` 还携带 `requested_model`、`served_model`、`system_fingerprint`，usage 保留 `completion_tokens_details.reasoning_tokens`、`prompt_cache_hit_tokens`、`prompt_cache_miss_tokens`、`prompt_tokens_details.cached_tokens` 的存在位（缺失为 unknown，显式 0 保留）。disabled 下即使供方返回 reasoning 也不投影。
- 未建模的非空响应字段不会被静默当成功：Router 以 `call.failed` + `unsupported_response_field` 结束，并携带只含 `path`/`length`/`sha256` 的有界 `diagnostics`（不落原文）。`finish_reason=aborted` 或 `insufficient_system_resource` 投影为 `call.interrupted`（`reason`/`finish_reason` 为原值），不是 completed 也不是 decode_error。这些事件只存在于 Router→Agent 内部 wire，不新增公开 Client 事件。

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
