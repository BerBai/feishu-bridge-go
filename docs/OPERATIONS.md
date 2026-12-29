# Operations

The Go bridge is protocol-compatible with the Python bridge: inbox and outbox JSONL records only gain optional fields. Card outbox entries keep a readable text fallback for rollback.

## Runtime files

All runtime files live in the configured data directory (the inbox file's directory unless `bridge.data_dir` is set):

- `inbox.jsonl` / `outbox.jsonl` — compatible JSONL protocol.
- `dedup.log` — 24-hour persistent deduplication index.
- `health.json` — listen heartbeat, written every 10 seconds.
- `token_cache.json` — tenant token cache, mode `0600`.
- `streams.json` — streaming card state.
- `policy_state.json` — per-chat bot streak state for the dual-floor circuit breaker (rule 18): streak count, distinct participating bots, last owner attention time (owner message or reaction resets; legacy `map[chat]int` files migrate on load).
- `api_usage.json` — local monthly API call estimate shown by `doctor`.
- `listen.lock` — single-instance lock shared with the Python bridge semantics.

## Setup

Create a new test or production app with the official one-click flow:

```bash
bridge --config /path/to/config.yaml setup --name 小满
```

Use `--update` for an existing app and `--group-msg` only when group history backfill permission (`im:message.group_msg`) is approved. Setup backs up an existing config, writes the new config with mode `0600`, locks the scanner as owner, fetches the bot identity, and runs a private-chat plus card-button self-test unless `--skip-self-test` is given. If a listener already holds `listen.lock`, setup skips the temporary listener instead of competing for messages.

Setup requests these tenant scopes (single source: `setup.BaseScopes`): `im:message`, `im:message:send_as_bot`, `im:message.p2p_msg:readonly`, `im:message.group_at_msg:readonly`, `im:message.group_at_msg.include_bot:readonly`, `im:chat:readonly`, `im:chat.members:read`, `im:resource`, `im:message.reactions:read`, `im:message:update`, `docx:document:readonly`, `wiki:wiki:readonly`, `sheets:spreadsheet:readonly`, `bitable:app:readonly`. The `include_bot` / `im:chat*` scopes are required for multi-bot groups (bot-included group @ events, chat/member visibility); they were added in v0.2.1 after a peer deployment proved setup was silently missing them. For any bot joining a multi-bot group, also enable `im:message.group_msg` (admin approval + publish) so disconnect windows can be backfilled — `doctor` reports `backfill_degraded` until it is live.

## Watchdog scripts (shipped with the bridge)

`scripts/run_listen.sh` (restart loop) and `scripts/listen-watchdog.sh`
(liveness judge, run it from cron every 60 seconds — a 5-minute cron interval means a 5-minute recovery delay by construction) ship in the repo
and are path-parameterized — copy them as-is, do not adapt paths by
hand: `BRIDGE_CONFIG` (default `~/workspace/muse-feishu-bridge/config.yaml`),
`BRIDGE_HEALTH` / `BRIDGE_LOG` (default under `<config dir>/data/`),
`BRIDGE_BIN` (default `<repo>/bin/bridge`), `BRIDGE_RUN_LISTEN`
(default `<repo>/scripts/run_listen.sh`). Both carry a version marker
(`bridge-watchdog-version` / `bridge-run-listen-version`); `doctor`
checks the marker and warns when the deployed copy is stale. If cron
runs a copy outside the repo, point `BRIDGE_WATCHDOG_SCRIPT` /
`BRIDGE_RUN_LISTEN_SCRIPT` at it so doctor checks the real copy.
Since v0.2.6 listen also self-exits on binary-mtime drift (disk binary
newer than the startup capture by >2s and stable for 10s), so pull +
rebuild takes effect via the restart loop even if the watchdog cron
round never actually executes the script body (observed 2026-12-29: a
scheduler checker judged connected+fresh rounds a no-op and skipped
the script, so drift repull never fired). The watchdog script (v4)
rewrites `data/watchdog_last_run` every round; `doctor` prints
`watchdog_last_run_age_seconds` and warns when it is missing/stale —
that distinguishes "script never ran" from "ran but chose not to act",
and drift that does not trigger a repull now logs the blocking reason.
The watchdog repulls listen on binary-mtime drift (fallback), relaunches
immediately when the recorded listen pid is dead and the restart loop
has not revived it within 25 seconds (VM replacement / vanished
process; the fast-crash `sleep 300` backoff is respected up to 360
seconds), identifies processes by exact `/proc` argv scoped to the
config (never `pgrep -f` substring matching, which self-matches the
watchdog's own path), and logs every non-healthy wait/relaunch/kill
decision with a timestamp so a missed relaunch leaves evidence. `doctor` also probes which
`setup.BaseScopes` are actually in effect (new tenant-token scope
list; `--skip-scopes` to skip offline).

## Switch checklist

Do not switch while the Python listener and Go listener would run against the same app at the same time. Feishu long connections are cluster-mode: only one client receives a given event.

1. Confirm the Go build passes `go test ./...` and `bridge doctor` with the target config.
2. Update restart/watchdog scripts before starting Go listen:
   - stop matching only the Python process name (`muse_feishu_bridge.cli listen`);
   - prefer `health.json` freshness (`updated_at` within 120 seconds) for liveness;
   - keep the same `listen.lock` single-instance guard.
3. Stop the Python listener.
4. Inspect the outbox. Let queued entries drain, or let the Go sender adopt them; do not leave a stale `sending` claim owned by a dead Python sender unexamined.
5. Start `bridge --config /path/to/config.yaml listen` under the restart wrapper.
6. Switch the hook poller to:

   ```bash
   bridge --config /path/to/config.yaml hook-poll --state-dir ~/hooks/state/feishu-inbox
   ```

7. Sync worker instructions for Go-only behavior:
   - streaming cards replace progress heartbeat messages for long tasks;
   - `kind=card_action` and `kind=reaction` inbox records wake the worker;
   - completion still means a confirmed send (`已发送…message_id=`) plus Get removal, never a DONE reaction.
   - long tasks report rounds with `bridge progress --stream <id> --round N --phase <phase> --detail <text>` and liveness with `bridge heartbeat --stream <id>`; declare `--quiet-until <seconds>` before long waits (subagent/browser/scan) so the stuck watchdog does not false-alarm;
   - stuck cards carry retry/abandon buttons: clicks arrive as `kind=card_action` with `card_action.stream_action=retry|abandon` and `stream_inbox_id` pointing at the original task. The bridge never closes the task itself — the main session decides.
8. Verify private chat, group mention, peer bot, non-designated group message, card button, reaction command, streaming card, and disconnect recovery.
9. Verify stuck detection on the test app: open a stream, stop reporting, expect warn card at 10m, stuck card + one private alert at 20m, recovery after a fresh `progress`, and the abandon button waking the worker. Also verify a `waiting_user` stream is never judged stuck and a `waiting_subagent` stream warns at 20m, not 10m.

## Doc reading (doc-read)

`bridge doc-read --url <feishu-link>` or `--token <token> --type docx|wiki|sheet|bitable [--out file]` prints Markdown.

- docx: document title + all blocks converted (headings, lists, code fences, tables, image/file placeholders `feishu-image:<token>`).
- wiki: resolves the node via wiki v2 get_node, then reads as docx, sheet, or bitable; mindnote/slides nodes report unsupported.
- sheet: every worksheet becomes a Markdown table (first row as header; caps 1000 rows x 100 cols per sheet).
- bitable (`/base/` links): lists data tables, pages through fields and records (cap 5000 records/table), renders one Markdown table per data table; multi-select, people, attachments, links, formulas, dates etc. convert to readable text.

Required tenant scopes: `docx:document:readonly`, `wiki:wiki:readonly`, `sheets:spreadsheet:readonly`, `bitable:app:readonly` (included in `setup` addons). To enable on an existing app: run `bridge setup --update` and confirm the QR page (publishes a new version), or enable the scopes in the Feishu open platform and publish a new version (sensitive scopes may need tenant-admin approval). The target document must also be visible to the app (sharing settings / wiki membership). Permission failures exit non-zero with the Feishu error code (e.g. 99991672) plus these steps.

## Mentions, attachments, inbox rotation

- Reply-format split (hybrid, owner-approved 2026-12-23): `bridge send-post --chat <id> --title <标题> --markdown-file <文件> [--mention ...] [--inbox-message-id <id>]` sends long-form Markdown as Feishu post rich text (single `md` tag; headings/lists/bold/quotes/code/links render, Markdown tables do not). Decision buttons, streaming cards, and real tables stay on `send-card`/`send-table`; short answers stay on `send`. Outbox entries use `payload_type=post` with a readable text fallback, so rollback senders degrade to text. Inbound post parsing preserves `md`/`code_block`/`hr` tags as Markdown.

- Real @ mentions: plain-text `@name` does not notify. Use `--mention <open_id>:<显示名>` (repeatable) on `send`, `send-card`, `send-table`, or `send-post`; the bridge prepends `<at user_id="...">` tags (deduplicated against tags already in the text). Cards get the tags injected as a leading markdown element and into the text fallback; post gets a leading `at`-tag row.
- Inbound attachments: standalone image/file/audio/video messages and images embedded in `post` rich text are downloaded to `data/attachments/<message_id>/` and recorded in inbox `attachments`; post text keeps the `[图片]` placeholder and appends the local path. Download failures are noted in the record text with the sanitized reason.
- Inbox monthly rotation tolerates malformed lines: good lines archive as before, bad lines are isolated verbatim to `inbox.bad.jsonl` instead of blocking rotation. `doctor` prints `inbox_bad_lines` (current-file bad lines + isolated count). Rotation still never archives unprocessed (`status=new`) records.

## Stuck detection

`listen` scans open streams every `stream.watch_interval_seconds` (default 15s). Verdicts use progress/heartbeat ages only — card PATCH failures never count as stuck. Defaults (retuned 2026-12-17 after two same-evening false alarms: a worker blocked in a long tool/subagent/browser call cannot emit progress or an independent heartbeat, so the old 5m/10m thresholds misjudged live work): warn at 600s without progress (heartbeat stale >180s; card note only, no private alert), stuck at 1200s (heartbeat >600s). Judging is phase-aware: `waiting_subagent`/`browser` thresholds double, `waiting_user` is exempt (the task waits on the owner). A fresh heartbeat or an active `quiet-until` downgrades to "slow" (card note, no alert); when a quiet window expires, the warn→stuck ramp restarts at the quiet deadline instead of jumping straight to stuck. Card/alert wording claims a stopped heartbeat only when an independent heartbeat (one arriving after the last progress) actually existed. A restarted listener grants streams whose last progress predates the restart a 600s grace before escalating them. Entering stuck sends one private alert (repeat at most every 10m, suppressed after a retry/abandon click); recovery sends one notice. Alerts go to `stream.stuck_alert_chat`, or the first allowlisted user's latest private chat. `doctor` prints thresholds plus open/stuck stream counts and the longest no-progress age.

## Multi-bot hook sync checklist

Workers must not edit their own hook definitions; each bot's main session
syncs the worker instructions against this list after every bridge release
(stale hook text was a recurring root cause of missed peer replies):

1. Peer list names every bot currently in the group; new-bot mutual
   registration (owner rule 31): register both `ou_` (this app's view)
   and `cli_` app_id forms, sync the hook peer list, and pass a real-@
   round-trip before calling it done. If listen was not reloaded, say so.
2. Circuit breaker is dual-floor (rule 18): owned task = hard cap 20 bot
   messages since last owner attention; unowned discussion stops when bot
   messages exceed participating bots; owner message or reaction resets
   and counts as attention (10-minute window). No legacy fixed-10 text.
3. A registered peer's real @ on an owned task must get a receipt/reply;
   the unowned-discussion floor never silences owned-task collaboration.
   Coordinators collecting reports reply first with what arrived, name who
   is missing, and give a wait bound — never silently wait for all.
4. Only the designated bot replies/reacts; messages @-ing other bots are
   closed silently (`done-silent`), no reaction, no reply.
5. Reply format split: long-form = `send-post`, decisions/streaming/real
   tables = `send-card`, short answers = `send`; always quote the inbox
   message; on completion remove Get only, never add a DONE reaction.
6. After `git pull`: rebuild; from v0.2.6 listen self-exits on drift
   and the restart loop reloads it (pre-0.2.6 running builds still need
   the watchdog repull or one manual reload), run `doctor`, report
   version + health + watchdog_last_run age + any peer app_id warnings
   in the group.

## Rollback

Stop the Go listener and restart the Python listener from `backup/local-2026-12-17`. Both versions read the same inbox/outbox files; queued card entries degrade to their text fallback under the Python sender. Before rollback, drain or explicitly account for queued `stream_*` entries because the Python sender cannot patch streaming cards.

Rollback triggers: within the first hour, any missed message, duplicate send, wrong Get reaction, or card callback failure that cannot be explained by Feishu-side permissions.
