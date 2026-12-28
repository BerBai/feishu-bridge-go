# feishu-bridge-go

Go reimplementation of the Muse–Feishu bridge. It preserves the JSONL inbox/outbox protocol used by the Python bridge while adding one-click app setup, card callbacks, reaction commands, message batching, persistent deduplication, configurable group policy, and streaming card updates.

## Commands

Reply-format split (hybrid, owner-approved 2026-12-23): long-form reading content (reports, research, recaps) goes out as `send-post` rich text; decision buttons, streaming progress, and real tables stay on cards; short answers stay plain text. Markdown tables do not render inside post — use `send-card` table components for those.

- `bridge setup` — create or update a Feishu bot app through the official one-click registration flow.
- `bridge listen` — run the long-connection listener and outbox sender.
- `bridge send`, `send-card`, `send-table`, `send-post`, `send-image`, `send-file` — queue and confirm delivery. `send`/`send-card`/`send-table`/`send-post` accept repeatable `--mention <open_id>:<显示名>` for real @ mentions (plain-text `@name` does not notify).
- `bridge edit` — edit text/cards or update/close a streaming card.
- `bridge progress` / `bridge heartbeat` — report task rounds and liveness to a streaming card; the listener watchdog warns (card note only) at 10m without progress and marks stuck at 20m (stuck cards carry retry/abandon buttons). Judging is phase-aware: `waiting_subagent`/`browser` thresholds double, `waiting_user` is exempt, a declared `quiet-until` restarts the warn→stuck ramp at its deadline, and a restarted listener grants pre-restart streams a 10m grace.
- `bridge react`, `react-batch`, `unreact`, `done-silent`, `enqueue`, `flush`, `history`, `get-message`, `doctor`, `hook-poll`.
- `bridge doc-read --url <链接>`（或 `--token <token> --type docx|wiki|sheet|bitable`，可 `--out 文件`）：读取飞书云文档/知识库/电子表格/多维表格并输出 Markdown。docx 按 Block 转 Markdown（标题、列表、代码块、表格、图片占位）；wiki 先解析节点再按类型读；电子表格逐工作表转 Markdown 表格；多维表格逐数据表分页拉记录转 Markdown 表格（复杂字段转可读文本）。
- 入站附件：独立图片/文件与 post 富文本内嵌图片均下载到 `data/attachments/` 并记入 inbox `attachments`；post 文本保留 `[图片]` 占位并附本地路径。inbox 月轮转对坏行容错：坏行隔离到 `inbox.bad.jsonl`，`doctor` 输出 `inbox_bad_lines` 计数。

Configuration defaults to `config.yaml`; pass `--config <path>` before the subcommand for another instance. Runtime data is stored beside the configured inbox path.

See `docs/OPERATIONS.md` for switching and rollback notes.
A sanitized Muse hook prompt template (placeholders only, no deployment-specific names, paths, or IDs) lives at `examples/muse-hook-prompt-template.md`.

Release notes and per-bot upgrade checklists: see `CHANGELOG.md`. Peer bots should register each other with both `open_id` and `app_id` in `peer_rules` (doctor warns when `app_id` is missing); `bridge doctor` prints the bot's own full app_id for mutual registration.
