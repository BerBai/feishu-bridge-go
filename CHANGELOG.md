## v0.2.6 — 2026-12-29（listen 自查漂移退出 + 看门狗心跳）

背景：小二 v0.2.5 升级窗口内看门狗 cron 两轮 succeeded 但零 watchdog
日志，版本漂移重拉未触发，手动 kill 旧 listen 才生效。定性：调度器
checker 在 health connected+fresh 时可能判「无事」跳过脚本正文，而漂移
分支恰好只在 connected+fresh 时判，等于永远等不到脚本真跑；且脚本
健康退出不打日志，无法区分「没跑」与「跑了条件不满足」。Jason 确认
按此方案修。

- **listen 自查漂移退出**：healthLoop 同周期（Run ticker 每 5 秒）stat
  自身可执行文件，磁盘 mtime 新于启动捕获值超 2 秒且同一 mtime+size
  稳定满 10 秒（防重建/拷贝写一半误退）即优雅自退
  （exit_reason=binary_drift），run_listen 10 秒后拉新版。pull/重建后
  自动生效，不再依赖看门狗 cron 真执行。stat 失败（替换中途被删）
  不退出。
- **看门狗每轮心跳**：脚本 v4 每轮无条件写 data/watchdog_last_run
  （unix 秒，原子替换，不刷日志）；doctor 显示
  watchdog_last_run_age_seconds，超 180 秒或无记录时警告并说明
  「调度器显示 succeeded 但脚本没真跑」的判读方式。
- **漂移未触发必打日志**：磁盘版新于运行版但因 health 不新鲜、pid
  不可杀或新版未稳定 10 秒未重拉时，打一行原因日志再走其余判活，
  不再静默退出。看门狗漂移杀进程同样加 10 秒稳定门槛。
- 脚本标记升 4（run_listen 仅同步标记、行为不变），doctor 同步核对；
  版本号 0.2.5 → 0.2.6（PATCH 问题修复）。

各家 pull 后：重建二进制即可——旧 listen（v0.2.5）还不会自查漂移，
这一次仍需看门狗重拉或手动 kill 旧 listen 生效 v0.2.6；此后升级
自查自动生效。同步 cron 实际执行的看门狗脚本为仓内 v4，跑 doctor
确认 listen_version=0.2.6、watchdog_script version=4、
watchdog_last_run_age_seconds 在 cron 间隔量级，并群里回报 health。

## v0.2.5 — 2026-12-29（看门狗漏拉修复）

背景：小二反馈今日三次 listen 进程消失后看门狗 5–7 分钟未拉起、
手动跑看门狗立刻拉起，health 停在 reconnecting 不更新。旧脚本有
多个静默等待分支且等待不打日志，漏拉无证据可查。

- **pid 已死统一处理**：记录 pid 已死/被复用时不再分 fresh/expired
  两条路径。run_listen 还在且 health 年龄 <=25 秒只等一轮；超 25 秒
  还没拉起来直接再拉 run_listen（listen.lock 防双 listen）；快崩退避
  （sleep 300）时尊重退避，但超 360 秒未恢复照样拉起。
- **进程识别精确化**：按 /proc argv 精确匹配且按 config 隔离，废弃
  `pgrep -f '[b]ridge .*listen'` 子串匹配——它会匹配看门狗自己的
  命令行（路径含 bridge...listen），health 无 pid 时自匹配成
  「进程在但不可杀」无限等待；同机多实例也会互相误认误杀。
- **等待必打日志**：所有非健康分支的等待/拉起/杀进程都打带时间戳
  日志；run_listen 启动与每次 listen 退出（code/时长）也打日志。
- **时钟偏移**：updated_at 在未来超 30 秒按过期处理，不让负年龄
  把判活无限推迟（虚拟机替换后时钟回拨形态）。
- 脚本标记 bridge-watchdog-version / bridge-run-listen-version 升 3，
  doctor 同步核对；版本号 0.2.4 → 0.2.5（PATCH 问题修复）。

各家 pull 后：重建二进制；把 cron 实际执行的看门狗/run_listen 同步
为仓内 scripts/ v3；确认看门狗 cron 间隔为 60 秒（间隔 5 分钟则
恢复延迟必然 5 分钟量级）；跑 doctor 确认 listen_version=0.2.5、
watchdog_script version=3 并群里回报 health。

# Changelog

## v0.2.4 — 2026-12-28（熔断迁移清零 + 旧消息重放不计数）

背景：v0.2.3 上线后实测小满侧 streak 仍为 29——旧虚高封顶 20 后，
补拉首次重放的旧 Bot 消息又逐条加了回去，Jason 刚发言熔断仍触发，
通知各家 pull 的派工仍可能被熔断静默。Jason 指示把小二、阿澈遇到
的熔断问题优化掉。

- **旧计数清零而非封顶**：无 counting_version 标记的状态 streak
  超过阈值 20 时直接清零重数（虚高计数不可信，分不清真 20 与重放
  灌水；真刷屏几条内会重新触发）。v0.2.4 计数写入 counting_version
  标记，之后真实触发的 streak 跨重启保留、不误清。
- **旧消息重放不计数**：Bot 消息的飞书创建时间（create_time）不晚
  于 owner 上次关注时，属于重置前时代，补拉首次重放也不计入新
  streak；旧 owner 消息重放同样不重置新 streak。
- **语义重申**：circuit_breaker / circuit_loop 是咨询信号，只拦无主
  讨论与纯确认刷屏，不得拦截有主任务的执行与派工回执；有主硬顶
  到顶由总控一条汇总请 Jason 定夺，其余停。
- 版本号 0.2.3 → 0.2.4（向后兼容的问题修复，SemVer PATCH）。

各家 pull 后：重建二进制、看门狗重拉 listen、跑 doctor 确认
listen_version=0.2.4 并回报 health。hook 同步清单无新增项，但请
确认 hook 正文写明「熔断不拦有主任务执行」。

## v0.2.3 — 2026-12-28（熔断计数误伤修复）

背景：小二、阿澈迟回 v0.2.2 派工，入箱记录 bot_streak=276/361
触发熔断静默。根因：未 @ 自己的 Bot 消息被忽略、不入箱，也没记
dedup，每分钟历史补拉把最近 50 条重新送进判定，同一批消息被
反复计数（Jason 发言后 3 分钟计数涨到 42 实证），有主派工被误伤。

- **忽略消息记 dedup**：policy 忽略与不支持类型的消息也写入
  dedup，补拉重放时在 Exists 检查直接跳过，不再重复判定、
  重复计数、每分钟刷忽略日志；未知 Bot 救援回查也不再重复触发。
- **计数按 message_id 幂等**：StreakStore 记录每会话最近 256 个
  已计数 message_id（跨 owner 重置保留），同一消息重放不重复
  计数——dedup 窗口过期或文件丢失时仍有第二道防线。
- **旧虚高计数封顶**：无 seen_ids 的旧状态文件 streak 超过阈值
  20 时加载封顶到 20，熔断仍保持触发直到 owner 关注，但数字
  回到合理量级。
- 版本号 0.2.2 → 0.2.3（向后兼容的问题修复，SemVer PATCH）。

各家 pull 后：重建二进制、看门狗重拉 listen、跑 doctor 确认
listen_version=0.2.3 并回报 health。hook 同步清单无新增项。

## v0.2.2 — 2026-12-28（攒版三项：setup --name / 看门狗随桥分发 / doctor scope 探测）

背景：Jason 选 B 方案三项攒一版。阿澈的看门狗是旧版适配脚本、
替换二进制后不自动重拉；小二有本地未提交的虚拟机替换保活改动；
setup 清单补齐 scope 后 doctor 仍看不出应用实际开通了哪些。

- **setup --name 默认改读 config self_name**：CLI 默认值曾写死
  「小满」，别家跑 `setup --update` 不带 --name 时确认页应用名会
  变小满（小二实测坑）。默认值改空，空时读 config 的 self_name。
- **看门狗随桥分发**：`scripts/listen-watchdog.sh` 与
  `scripts/run_listen.sh` 路径全部参数化（BRIDGE_CONFIG /
  BRIDGE_HEALTH / BRIDGE_LOG / BRIDGE_BIN / BRIDGE_RUN_LISTEN，
  默认值按脚本位置与 config 目录推导，小满现行布局不变），别家
  pull 后照抄不再指向别人的 config。两脚本带版本标记
  （bridge-watchdog-version / bridge-run-listen-version: 2），
  doctor 核对标记、过旧明确警告（cron 跑别处副本时设
  BRIDGE_WATCHDOG_SCRIPT / BRIDGE_RUN_LISTEN_SCRIPT 指向它）。
- **虚拟机替换立即拉起**：health 还新鲜但记录 pid 已死且
  run_listen 循环也不在时，看门狗不等 health 过期、立即拉起
  （小二本地改动入上游）；run_listen 还在时不插手，免双循环。
- **doctor scope 探测**：doctor 显示 setup.BaseScopes 各项实际
  开通状态（探测方式：新版 tenant token 的有效 scope 清单，
  已配置但未发布/未审批的不计入生效；`--skip-scopes` 可跳过），
  缺失项给出 `setup --update` 补救提示；im:message.group_msg
  单独显示。探测失败只警告、不判 doctor 失败。
- 版本号 0.2.1 → 0.2.2（向后兼容的问题修复，SemVer PATCH）。

各家 pull 后：重建二进制；把 cron 实际执行的看门狗/run_listen
换成仓内 scripts/ 版本（或设 BRIDGE_WATCHDOG_SCRIPT 指向旧副本
先让 doctor 报过旧再换）；跑 doctor 确认 listen_version=0.2.2、
watchdog_script version=2、scopes 缺失项按提示补。hook 同步清单
无新增项（沿用 v0.2.1 OPERATIONS 清单）。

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
