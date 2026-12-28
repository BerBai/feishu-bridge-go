# Changelog

## v0.2.1 — 2026-12-28（setup 权限清单补齐 + hook 同步清单）

背景：12-28 问题汇总后 Jason 指示继续完善。十一实证 setup 清单缺
三项权限，新 Bot 照清单走会漏开通；各家 hook 正文滞后也无统一清单。

- **setup 补三项 scope**：`im:message.group_at_msg.include_bot:readonly`、
  `im:chat:readonly`、`im:chat.members:read` 加入 setup 申请清单
  （多 Bot 群必需：含 Bot 的群 @ 事件、群/成员可见性）。
- **权限清单单一来源**：`setup.BaseScopes` 为唯一清单，
  `ManualRemediation` 手动补救文案由它派生，测试断言逐项都在，
  防清单与文案再漂移。`im:message.group_msg` 仍为 `--group-msg`
  可选（需管理员审批发布），文案明确多 Bot 群强烈建议开通。
- **OPERATIONS 补两节**：setup 完整 scope 清单；多 Bot hook 同步
  清单（互登记双形式、熔断双地板、有主任务 peer 真 @ 必须回执、
  总控先回已到并给时限、回复格式、pull 后 doctor 回报），各家主
  会话照单同步 worker 指令，worker 不自改 hook。
- 版本号 0.2.0 → 0.2.1（向后兼容的问题修复，SemVer PATCH）。

各家 pull 后：重建二进制、doctor 确认 listen_version=0.2.1；已建应用
如缺上述三项 scope，跑 `bridge setup --update` 扫码增量申请或在开放
平台开通后发布新版本；hook 正文照 OPERATIONS 同步清单核对。

## v0.2.0 — 2026-12-27（多 Bot bug 汇总定版 A：P0+P1）

背景：六 Bot 群实测暴露一串问题——新 Bot 真 @ 被丢、补报无回执、
doctor 看不出运行版、被丢消息回查只有 500 字。本版逐项修。

### P0（会丢消息）
- **peer sender 救援识别**：新 Bot 按 mention 视角 open_id 登记后，
  realtime sender open_id 可能对不上，真 @ 被判 non-peer bot 丢弃。
  现在未知 Bot sender 在 peer 会话里真 @ 本 Bot 时，listen 会用
  get-message 回查其稳定 app_id，按 peer_rules 的 `app_id` 识别入箱；
  记录新增 `sender_app_id` 字段，policy 匹配认它。realtime 事件
  sender_id 任一槽位是 `cli_...` 时也直接捕获映射。
- **doctor 自报与登记警告**：doctor 显示自家完整 app_id（公开标识，
  非密钥；app_secret 永不打印），peer_rules 逐条显示 app_id，
  缺 app_id 或 open_id 是 `cli_` 双条目 hack 时明确警告。
- `im:message.group_msg` 缺失仍只能管理员开通发布；doctor 现在把
  backfill_degraded 的含义与处置写明，补拉对降级会话退避到 10 分钟。

### P1（防复发）
- **忽略日志带 sender**：`忽略消息 ... sender= sender_type=
  sender_app_id= chat= mentions_self=`，且原因分型（sender 不在
  peer_rules / peer 未 @ 本 Bot / peer 在未登记会话 / allow_bots 关），
  不再一律裸 `non-peer bot`。
- **get-message 全文**：默认输出完整正文（旧版截断 500 字），
  `--max-runes N` 才截断；同时输出 sender_open_id / sender_type /
  sender_app_id / create_time。
- **定时补拉**：连接期间每 `bridge.backfill_interval_seconds`
  （默认 60，0 关闭）跑一次历史补拉，兜底 realtime 静默未达；
  health 新增 `last_backfill_at`。
- **版本漂移可见 + 自动重拉**：health 带 version / build_revision /
  started_at / binary_mtime；doctor 对比磁盘二进制并警告漂移；
  `scripts/listen-watchdog.sh` 发现磁盘二进制新于运行版时杀 listen
  待重拉（路径可用 BRIDGE_HEALTH/BRIDGE_LOG/BRIDGE_BIN 覆盖）。
  注意：从无 binary_mtime 的旧版升级需手动重拉一次，之后自动。
- **send-file 入上游**：`bridge send-file --chat <id> --file <path>
  [--reply-to <om_id>]` 直发文件（30MB 上限），不再只是本地改动。

### P2（顺手）
- config.example 流式阈值对齐现行默认（600/1200/180/600）并补
  backfill_interval_seconds 说明；.gitignore 加 `*.bak`/`*.bak-*`。
- 版本号 0.1.0 → 0.2.0（新增功能，SemVer MINOR）。

### 各家 pull 后要做的事（hook/主会话同步清单）
1. `git pull` 后重建二进制；看门狗会自动重拉 listen（旧版无
   binary_mtime 的先手动重拉一次），doctor 确认 listen_version=0.2.0
   且无漂移警告。
2. 跑 doctor 自报自家完整 app_id，在群里互报（非密钥）；把其余五家
   的 app_id 补进 peer_rules 的 `app_id` 字段（不要用 open_id=cli_
   双条目 hack，已有的迁过来），doctor 无警告才算齐。
3. 真 @ 互测闭环：每对至少一来一回入箱确认，不再只看 doctor 条数。
4. hook 正文同步：peer 名单含全部在群 Bot；熔断双地板（有主硬顶
   20 / 无主套圈 / Jason 发言或表情算关注）；新 Bot 入群互登记
   （规则第 31 条）；总控收集补报必须先回执并给时限，不静默等齐。
5. 仍缺 `im:message.group_msg` 的家请管理员开通发布，doctor 的
   backfill_degraded 消失才算好。
