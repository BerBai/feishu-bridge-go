# feishu-bridge-go

Go reimplementation of the Muse–Feishu bridge. It preserves the JSONL inbox/outbox protocol used by the Python bridge while adding one-click app setup, card callbacks, reaction commands, message batching, persistent deduplication, configurable group policy, and streaming card updates.

## Commands

- `bridge setup` — create or update a Feishu bot app through the official one-click registration flow.
- `bridge listen` — run the long-connection listener and outbox sender.
- `bridge send`, `send-card`, `send-table`, `send-image` — queue and confirm delivery.
- `bridge edit` — edit text/cards or update/close a streaming card.
- `bridge progress` / `bridge heartbeat` — report task rounds and liveness to a streaming card; the listener watchdog warns at 5m without progress and marks stuck at 10m (stuck cards carry retry/abandon buttons).
- `bridge react`, `react-batch`, `unreact`, `done-silent`, `enqueue`, `flush`, `history`, `get-message`, `doctor`, `hook-poll`.
- `bridge doc-read --url <链接>`（或 `--token <token> --type docx|wiki|sheet`，可 `--out 文件`）：读取飞书云文档/知识库/电子表格并输出 Markdown。docx 按 Block 转 Markdown（标题、列表、代码块、表格、图片占位）；wiki 先解析节点再按类型读；电子表格逐工作表转 Markdown 表格。

Configuration defaults to `config.yaml`; pass `--config <path>` before the subcommand for another instance. Runtime data is stored beside the configured inbox path.

See `docs/OPERATIONS.md` for switching and rollback notes.
