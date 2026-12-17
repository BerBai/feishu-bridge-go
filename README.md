# feishu-bridge-go

Go reimplementation of the Muse–Feishu bridge. It preserves the JSONL inbox/outbox protocol used by the Python bridge while adding one-click app setup, card callbacks, reaction commands, message batching, persistent deduplication, configurable group policy, and streaming card updates.

## Commands

- `bridge setup` — create or update a Feishu bot app through the official one-click registration flow.
- `bridge listen` — run the long-connection listener and outbox sender.
- `bridge send`, `send-card`, `send-table`, `send-image` — queue and confirm delivery.
- `bridge edit` — edit text/cards or update/close a streaming card.
- `bridge progress` / `bridge heartbeat` — report task rounds and liveness to a streaming card; the listener watchdog warns at 5m without progress and marks stuck at 10m (stuck cards carry retry/abandon buttons).
- `bridge react`, `react-batch`, `unreact`, `done-silent`, `enqueue`, `flush`, `history`, `get-message`, `doctor`, `hook-poll`.

Configuration defaults to `config.yaml`; pass `--config <path>` before the subcommand for another instance. Runtime data is stored beside the configured inbox path.

See `docs/OPERATIONS.md` for switching and rollback notes.
