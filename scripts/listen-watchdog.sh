#!/usr/bin/env bash
# bridge-watchdog-version: 4
# Go 桥看门狗：按连接状态判活，不只看 health 新鲜度。建议 cron 每 60 秒跑一轮；
# 间隔拉到 5 分钟，恢复延迟就必然是 5 分钟量级（2026-12-29 小二反馈漏拉
# 5–7 分钟，排查时先核对 cron 实际间隔与本脚本日志时间戳）。
# 2026-12-17 71 分钟断线教训：healthLoop 每 10 秒无条件刷新 updated_at，
# 进程活着但 WS 已死时旧判活永远「新鲜」；且旧逻辑在 health 过期但进程在时
# 无限「等待自愈」。判活规则：
#   1. health 新鲜且 ws_state=connected 且帧未停滞 → 健康，退出（不打日志）。
#   2. 记录 pid 已死（或 pid 被复用、cmdline 不是 bridge listen）：统一立即
#      处理，不再分 fresh/expired 两条路径。run_listen 还在且 health 年龄
#      <=25 秒时只等一轮（它 10 秒内自会重拉）；超过 25 秒还没拉起来说明
#      循环卡住/被停，直接再拉一个 run_listen（listen.lock 防双 listen，
#      旧循环醒来抢不到锁会自行退出计数）。run_listen 处于快崩退避
#      （sleep 300 子进程）时尊重退避不插手，但 health 年龄超 360 秒
#      （退避本应结束）仍未恢复则照样拉起。2026-12-29 前旧逻辑在
#      run_listen 还在时无限静默等待、health 过期后又无条件拉第二个
#      循环，两头都漏：等待无日志、拉起不判重。
#   3. ws_state 非 connected 且 not_connected_since 超 180 秒 → 杀 listen，
#      run_listen 自重启循环 10 秒后重拉（listen 自身 120 秒自退是第一道）。
#   4. health 过期（>120 秒）但 listen 进程还在 → 杀进程待重拉；health
#      缺失/无 pid 且无 listen 进程 → 拉起 run_listen。进程识别一律按
#      /proc argv 精确匹配（argv 末项为 listen 且 argv0 是 bridge），
#      不用 pgrep -f 子串匹配——旧版 `pgrep -f '[b]ridge .*listen'` 会
#      匹配到看门狗自己的命令行（路径含 feishu-bridge-go/.../listen-
#      watchdog.sh），health 无 pid 时自匹配成「进程在但不可杀」无限等。
#   5. ws_state=connected 但 last_frame_at（物理连接入站字节时刻，含 pong）
#      超 720 秒未更新 → 假 connected，杀进程待重拉（listen 自身 600 秒帧
#      静默自退是第一道，这里兜底）。2026-12-18 凌晨教训：只看 ws_state 与
#      日志静默会误判断线，必须有独立于 SDK 回调的帧时刻判据。
#   6. 版本漂移：磁盘 bin/bridge 的 mtime 新于 health.binary_mtime（运行版
#      构建时刻）超 2 秒、且磁盘版已稳定至少 10 秒（防重建写一半误杀）
#      → 杀 listen 待重拉，让 pull/重建后的新版真正生效（2026-12-27 多家
#      运行版旧于磁盘版、新登记不生效且 doctor 看不出）。health 无
#      binary_mtime（旧版）时不判，避免误杀。漂移存在但条件不满足
#      （health 不新鲜/pid 不可杀/新版未稳定）时打一行日志说明卡在哪，
#      不再静默退出（2026-12-29 小二漂移窗口零日志、无从定位）。
#      v0.2.6 起 listen 自身也自查漂移退出，本规则退为兜底。
#   7. 时钟偏移：updated_at 在未来超 30 秒（虚拟机替换后时钟回拨）不算
#      新鲜，按过期处理并打日志，不让负年龄把判活无限推迟。
# 所有非健康分支的等待/拉起/杀进程都打带时间戳日志：静默等待等于漏拉
# 无证据（2026-12-29 小二三次漏拉均无日志可查）。
# 每轮无条件写心跳文件 watchdog_last_run（unix 秒，不刷日志）：doctor
# 据此区分「脚本没真跑」（调度器 checker 判无事跳过正文，2026-12-29
# 漂移重拉永不触发的根因形态）与「跑了但条件不满足」。
# 路径全部可覆盖，别家 pull 后照抄即可（此前写死小满目录，照抄会
# 指向别人的 config/health）：
#   BRIDGE_CONFIG     配置，默认 ~/workspace/muse-feishu-bridge/config.yaml
#   BRIDGE_HEALTH     默认 <config 目录>/data/health.json
#   BRIDGE_LOG        默认 <config 目录>/data/listen-go.log
#   BRIDGE_BIN        默认 <仓根>/bin/bridge（按脚本位置推导）
#   BRIDGE_RUN_LISTEN 默认 <仓根>/scripts/run_listen.sh
#   BRIDGE_WATCHDOG_HEARTBEAT 默认 <config 目录>/data/watchdog_last_run
# doctor 会核对本脚本的 bridge-watchdog-version 标记，cron 跑的是别处
# 旧副本时设 BRIDGE_WATCHDOG_SCRIPT 指向它，doctor 才能查出过旧。
set -u
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(dirname "$SCRIPT_DIR")"
CONFIG="${BRIDGE_CONFIG:-$HOME/workspace/muse-feishu-bridge/config.yaml}"
HEALTH="${BRIDGE_HEALTH:-$(dirname "$CONFIG")/data/health.json}"
LOG="${BRIDGE_LOG:-$(dirname "$CONFIG")/data/listen-go.log}"
BRIDGE_BIN="${BRIDGE_BIN:-$REPO_ROOT/bin/bridge}"
RUN_LISTEN="${BRIDGE_RUN_LISTEN:-$REPO_ROOT/scripts/run_listen.sh}"
HEARTBEAT="${BRIDGE_WATCHDOG_HEARTBEAT:-$(dirname "$CONFIG")/data/watchdog_last_run}"
mkdir -p "$(dirname "$LOG")" "$(dirname "$HEARTBEAT")"
now=$(date +%s)
# 心跳先行：本轮只要真执行到这里就留痕，与后面判活分支无关。
printf '%s\n' "$now" >"$HEARTBEAT.tmp.$$" 2>/dev/null && mv -f "$HEARTBEAT.tmp.$$" "$HEARTBEAT" 2>/dev/null || true

log() { echo "$(date '+%F %T') watchdog: $*" >>"$LOG"; }
pull_run_listen() {
  BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
}

pid=0; ws_state=""; upd=0; ncs=0; frame=0; bin_mtime=0; started=0
if [ -f "$HEALTH" ]; then
  read -r pid ws_state upd ncs frame bin_mtime started <<EOF
$(python3 -c "
import json
try:
    h = json.load(open('$HEALTH'))
    print(int(h.get('pid') or 0), h.get('ws_state') or '-', int(h.get('updated_at') or 0), int(h.get('not_connected_since') or 0), int(h.get('last_frame_at') or 0), int(h.get('binary_mtime') or 0), int(h.get('started_at') or 0))
except Exception:
    print(0, '-', 0, 0, 0, 0, 0)
" 2>/dev/null || echo "0 - 0 0 0 0 0")
EOF
fi
age=$((now-upd))
fresh=0
if [ "$upd" -gt 0 ] && [ "$age" -le 120 ] && [ "$age" -ge -30 ]; then fresh=1; fi

# 精确进程扫描（/proc argv）：输出 run_listen 是否在、是否快崩退避中、
# 任一 bridge listen 的 pid（无则 0）。argv 精确匹配避免 pgrep -f 子串
# 自匹配与探查命令行误匹配（2026-12-19、2026-12-29 两次实测）。
read -r run_listen_present run_listen_backoff any_listen_pid <<EOF
$(RUN_LISTEN_PATH="$RUN_LISTEN" BRIDGE_BIN_PATH="$BRIDGE_BIN" CONFIG_PATH="$CONFIG" SELF_PID="$$" python3 -c "
import os
run_listen = os.environ['RUN_LISTEN_PATH']
bridge_bin = os.environ['BRIDGE_BIN_PATH']
config_path = os.environ['CONFIG_PATH']
self_pid = int(os.environ['SELF_PID'])
def argv_of(pid):
    try:
        raw = open('/proc/%d/cmdline' % pid, 'rb').read()
    except Exception:
        return []
    return [a.decode('utf-8', 'replace') for a in raw.split(b'\0') if a]
def ppid_of(pid):
    try:
        stat = open('/proc/%d/stat' % pid).read()
        return int(stat[stat.rfind(')') + 2:].split()[1])
    except Exception:
        return 0
pids = [int(d) for d in os.listdir('/proc') if d.isdigit()]
rl_pids = []
any_listen = 0
for pid in pids:
    if pid == self_pid:
        continue
    argv = argv_of(pid)
    if not argv:
        continue
    if argv[0] == run_listen or (len(argv) > 1 and argv[1] == run_listen and os.path.basename(argv[0]) in ('bash', 'sh')):
        rl_pids.append(pid)
    # listen 必须属于本 config：同机多实例/测试进程不能互相误认误杀
    # （2026-12-29 模拟实测误认本机真实 listen）。无 --config 时按
    # 二进制路径认。
    if argv[-1] == 'listen' and ((config_path in argv) or ('--config' not in argv and argv[0] == bridge_bin)):
        any_listen = pid
backoff = 0
for pid in pids:
    if ppid_of(pid) in rl_pids:
        argv = argv_of(pid)
        if len(argv) > 1 and os.path.basename(argv[0]) == 'sleep' and argv[1] == '300':
            backoff = 1
print(1 if rl_pids else 0, backoff, any_listen)
" 2>/dev/null || echo "0 0 0")
EOF

pid_is_listen() {
  [ "$pid" -gt 0 ] && [ "$any_listen_pid" = "$pid" ]
}

kill_pid() {
  # 只杀已确认 argv 是 bridge listen 的 pid。先 SIGTERM 给 5 秒优雅退出；
  # 仍活着说明卡在退出路径上，升级 SIGKILL，否则每轮重复发 SIGTERM
  # 也救不回来。
  local target="$1"
  kill "$target" 2>/dev/null || return 1
  for _ in 1 2 3 4 5; do
    kill -0 "$target" 2>/dev/null || return 0
    sleep 1
  done
  if kill -0 "$target" 2>/dev/null; then
    log "listen(pid=$target) SIGTERM 后 5s 未退出，升级 SIGKILL"
    kill -9 "$target" 2>/dev/null || true
  fi
  return 0
}

# 规则 2：记录 pid 已死/被复用，统一处理（虚拟机替换、进程消失都走这里）。
if [ "$pid" -gt 0 ] && ! pid_is_listen; then
  if [ "$any_listen_pid" -gt 0 ] && [ "$age" -le 120 ]; then
    # 另一个 listen 已在跑（新实例还没写 health），不重复拉。
    log "health pid=$pid 已死但已有 listen(pid=$any_listen_pid) 在跑，等待其写 health（age=${age}s）"
    exit 0
  fi
  if [ "$run_listen_present" = 1 ] && [ "$run_listen_backoff" = 1 ] && [ "$age" -le 360 ]; then
    log "listen pid=$pid 已死，run_listen 快崩退避中（sleep 300），尊重退避等待（age=${age}s）"
    exit 0
  fi
  if [ "$run_listen_present" = 1 ] && [ "$age" -le 25 ] && [ "$age" -ge -30 ]; then
    log "listen pid=$pid 已死，run_listen 还在，等待其 10 秒内重拉（age=${age}s）"
    exit 0
  fi
  log "listen pid=$pid 已死且未被重拉（age=${age}s ws_state=$ws_state run_listen_present=$run_listen_present backoff=$run_listen_backoff），拉起 run_listen"
  pull_run_listen
  exit 0
fi

# 规则 6：版本漂移。漂移存在但没触发重拉时必须留一行原因日志。
disk_mtime=0
if [ -f "$BRIDGE_BIN" ]; then
  disk_mtime=$(stat -c %Y "$BRIDGE_BIN" 2>/dev/null || echo 0)
fi
if [ "$bin_mtime" -gt 0 ] && [ "$disk_mtime" -gt $((bin_mtime + 2)) ]; then
  if [ "$fresh" = 1 ] && pid_is_listen && [ $((now - disk_mtime)) -ge 10 ]; then
    if kill_pid "$pid"; then
      log "磁盘二进制新于运行版（disk=$disk_mtime running=$bin_mtime），杀 listen(pid=$pid) 待重拉新版"
      exit 0
    fi
    log "版本漂移（disk=$disk_mtime running=$bin_mtime）但 kill listen(pid=$pid) 失败，等待下一轮"
  else
    log "版本漂移存在但未触发重拉（disk=$disk_mtime running=$bin_mtime fresh=$fresh pid=$pid any_listen_pid=$any_listen_pid disk_age=$((now - disk_mtime))s），继续走其余判活规则"
  fi
fi

if [ "$fresh" = 1 ] && [ "$ws_state" = "connected" ]; then
  # 规则 5：假 connected 兜底。last_frame_at=0（旧二进制或从未拨通）时不判。
  if [ "$frame" -gt 0 ] && [ $((now-frame)) -gt 720 ]; then
    if pid_is_listen && kill_pid "$pid"; then
      log "ws_state=connected 但 last_frame_at 已停滞 $((now-frame))s，杀 listen(pid=$pid) 待重拉"
    else
      log "帧停滞 $((now-frame))s 但 pid=$pid 不可杀，拉起 run_listen"
      pull_run_listen
    fi
  fi
  exit 0
fi

if [ "$fresh" = 1 ]; then
  # 规则 3：连接非 connected。有 not_connected_since 时按时长判；无此字段
  # （旧二进制/starting）时按 started_at 判，超 180 秒仍未连上就杀。
  if [ "$ncs" -gt 0 ]; then
    if [ $((now-ncs)) -gt 180 ]; then
      if pid_is_listen && kill_pid "$pid"; then
        log "ws_state=$ws_state 已持续 $((now-ncs))s，杀 listen(pid=$pid) 待重拉"
      else
        log "ws_state=$ws_state 已持续 $((now-ncs))s，但 pid=$pid 不可杀，拉起 run_listen"
        pull_run_listen
      fi
    else
      log "ws_state=$ws_state 已持续 $((now-ncs))s，未超 180s，等待自愈/自退（pid=$pid）"
    fi
    exit 0
  fi
  if [ "$started" -gt 0 ] && [ $((now-started)) -gt 180 ]; then
    if pid_is_listen && kill_pid "$pid"; then
      log "ws_state=$ws_state 无 not_connected_since 且启动已 $((now-started))s 未连上，杀 listen(pid=$pid) 待重拉"
    else
      log "ws_state=$ws_state 启动已 $((now-started))s 未连上，但 pid=$pid 不可杀，拉起 run_listen"
      pull_run_listen
    fi
    exit 0
  fi
  log "ws_state=$ws_state 无 not_connected_since，启动未超 180s，等待（pid=$pid）"
  exit 0
fi

# health 过期/缺失/时钟偏移（规则 4、7）。pid 已死已在规则 2 处理，
# 到这里 pid 要么活着是 listen，要么 health 无 pid。
if [ "$upd" -gt 0 ] && [ "$age" -lt -30 ]; then
  log "health updated_at 在未来 $((-age))s（时钟偏移？），按过期处理"
fi
if pid_is_listen; then
  if kill_pid "$pid"; then
    log "health 过期(${age}s)但进程在，杀 listen(pid=$pid) 待重拉"
    exit 0
  fi
  log "health 过期(${age}s)且 listen(pid=$pid) 不可杀，等待下一轮"
  exit 0
fi
if [ "$any_listen_pid" -gt 0 ]; then
  # health 无 pid 但有 listen 在跑且 health 已过期：它不写 health，杀掉重拉。
  if kill_pid "$any_listen_pid"; then
    log "health 过期/缺失(${age}s)且 listen(pid=$any_listen_pid) 不写 health，杀掉待重拉"
    if [ "$run_listen_present" != 1 ]; then pull_run_listen; fi
    exit 0
  fi
fi
log "listen 不在/假死（health age=${age}s ws_state=$ws_state），已拉起 run_listen"
pull_run_listen
