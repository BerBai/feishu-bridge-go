#!/usr/bin/env bash
# bridge-watchdog-version: 2
# Go 桥看门狗：按连接状态判活，不只看 health 新鲜度。
# 2026-12-17 71 分钟断线教训：healthLoop 每 10 秒无条件刷新 updated_at，
# 进程活着但 WS 已死时旧判活永远「新鲜」；且旧逻辑在 health 过期但进程在时
# 无限「等待自愈」。新判活三条：
#   1. health 新鲜且 ws_state=connected → 健康，退出。
#   2. ws_state 非 connected 且 not_connected_since 超 180 秒 → 杀 listen 进程，
#      run_listen 自重启循环会在 10 秒后重拉（listen 自身 120 秒自退是第一道，这里兜底）。
#   3. health 过期（>120 秒）：进程在则杀进程待重拉，进程不在则拉起 run_listen。
#   4. ws_state=connected 但 last_frame_at（物理连接入站字节时刻，含 pong）
#      超 720 秒未更新 → 假 connected，杀进程待重拉（listen 自身 600 秒帧静默
#      自退是第一道，这里兜底）。2026-12-18 凌晨教训：只看 ws_state 与日志
#      静默会误判断线，必须有独立于 SDK 回调的帧时刻判据。
#   5. 版本漂移：磁盘 bin/bridge 的 mtime 新于 health.binary_mtime（运行版
#      构建时刻）超 2 秒 → 杀 listen 待重拉，让 pull/重建后的新版真正生效
#      （2026-12-27 多家运行版旧于磁盘版、新登记不生效且 doctor 看不出）。
#      health 无 binary_mtime（旧版）时不判，避免误杀；旧版升级到带此字段
#      的版本需手动重拉一次，之后自动。
#   6. 虚拟机替换立即拉起：health 还新鲜但记录 pid 已死（或 pid 被复用、
#      cmdline 不是 bridge listen）且 run_listen 循环也不在了 → 不等
#      health 过期，立即拉起 run_listen（小二 2026-12-28 本地改动入上游；
#      VM 替换后旧 pid/run_listen 一起消失，旧逻辑要白等 120 秒）。
#      run_listen 还在时它 10 秒内自会重拉，看门狗不插手，避免双循环。
# 路径全部可覆盖，别家 pull 后照抄即可（此前写死小满目录，照抄会
# 指向别人的 config/health）：
#   BRIDGE_CONFIG     配置，默认 ~/workspace/muse-feishu-bridge/config.yaml
#   BRIDGE_HEALTH     默认 <config 目录>/data/health.json
#   BRIDGE_LOG        默认 <config 目录>/data/listen-go.log
#   BRIDGE_BIN        默认 <仓根>/bin/bridge（按脚本位置推导）
#   BRIDGE_RUN_LISTEN 默认 <仓根>/scripts/run_listen.sh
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
mkdir -p "$(dirname "$LOG")"
now=$(date +%s)

pid=0; ws_state=""; upd=0; ncs=0; frame=0; bin_mtime=0
if [ -f "$HEALTH" ]; then
  read -r pid ws_state upd ncs frame bin_mtime <<EOF
$(python3 -c "
import json
try:
    h = json.load(open('$HEALTH'))
    print(int(h.get('pid') or 0), h.get('ws_state') or '', int(h.get('updated_at') or 0), int(h.get('not_connected_since') or 0), int(h.get('last_frame_at') or 0), int(h.get('binary_mtime') or 0))
except Exception:
    print(0, '', 0, 0, 0, 0)
" 2>/dev/null || echo "0  0 0 0 0")
EOF
fi
fresh=0
[ $((now-upd)) -le 120 ] && fresh=1

pid_is_listen() {
  [ "$pid" -gt 0 ] && kill -0 "$pid" 2>/dev/null &&
    tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -q "listen"
}

# 判据 6：health 新鲜但 listen 与 run_listen 都不在（虚拟机替换形态）。
# pid=0（health 无 pid 字段）时不判，交给下面的过期分支。
if [ "$fresh" = 1 ] && [ "$pid" -gt 0 ] && ! pid_is_listen; then
  if pgrep -af '[r]un_listen\.sh' 2>/dev/null | grep -qF "$RUN_LISTEN"; then
    exit 0 # run_listen 还在，10 秒内自会重拉，不插手免双循环
  fi
  echo "$(date '+%F %T') watchdog: health 新鲜但 pid=$pid 已死且 run_listen 不在（虚拟机替换？），立即拉起" >>"$LOG"
  BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
  exit 0
fi

kill_listen() {
  # 只杀 health.json 记录的 pid，且确认其 cmdline 是 bridge listen，避免误杀。
  # 先 SIGTERM 给 5 秒优雅退出；仍活着说明卡在退出路径上，升级 SIGKILL，
  # 否则每轮看门狗重复发 SIGTERM 也救不回来。
  if [ "$pid" -gt 0 ] && kill -0 "$pid" 2>/dev/null; then
    if tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -q "listen"; then
      kill "$pid" 2>/dev/null || true
      for _ in 1 2 3 4 5; do
        kill -0 "$pid" 2>/dev/null || return 0
        sleep 1
      done
      if kill -0 "$pid" 2>/dev/null; then
        echo "$(date '+%F %T') watchdog: listen(pid=$pid) SIGTERM 后 5s 未退出，升级 SIGKILL" >>"$LOG"
        kill -9 "$pid" 2>/dev/null || true
      fi
      return 0
    fi
  fi
  return 1
}

if [ "$fresh" = 1 ] && [ "$bin_mtime" -gt 0 ] && [ -f "$BRIDGE_BIN" ]; then
  disk_mtime=$(stat -c %Y "$BRIDGE_BIN" 2>/dev/null || echo 0)
  if [ "$disk_mtime" -gt $((bin_mtime + 2)) ]; then
    if kill_listen; then
      echo "$(date '+%F %T') watchdog: 磁盘二进制新于运行版（disk=$disk_mtime running=$bin_mtime），杀 listen(pid=$pid) 待重拉新版" >>"$LOG"
      exit 0
    fi
  fi
fi

if [ "$fresh" = 1 ] && [ "$ws_state" = "connected" ]; then
  # 假 connected 兜底：入站字节（pong/事件）超 720 秒未更新说明连接已死但
  # 状态未迁移。last_frame_at=0（旧二进制或从未拨通）时不判，避免误杀。
  if [ "$frame" -gt 0 ] && [ $((now-frame)) -gt 720 ]; then
    if kill_listen; then
      echo "$(date '+%F %T') watchdog: ws_state=connected 但 last_frame_at 已停滞 $((now-frame))s，杀 listen(pid=$pid) 待重拉" >>"$LOG"
    else
      echo "$(date '+%F %T') watchdog: 帧停滞 $((now-frame))s 但 pid=$pid 不可杀，拉起 run_listen" >>"$LOG"
      BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
    fi
  fi
  exit 0
fi

if [ "$fresh" = 1 ] && [ "$ws_state" != "connected" ]; then
  # 连接非 connected：有 not_connected_since 时按时长判；旧二进制无此字段时，
  # disconnected/reconnecting 直接按假死处理（自退本应在 120 秒内发生）。
  if [ "$ncs" -gt 0 ]; then
    if [ $((now-ncs)) -gt 180 ]; then
      if kill_listen; then
        echo "$(date '+%F %T') watchdog: ws_state=$ws_state 已持续 $((now-ncs))s，杀 listen(pid=$pid) 待重拉" >>"$LOG"
      else
        echo "$(date '+%F %T') watchdog: ws_state=$ws_state 已持续 $((now-ncs))s，但 pid=$pid 不可杀，拉起 run_listen" >>"$LOG"
        BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
      fi
    fi
    exit 0
  fi
  case "$ws_state" in
    disconnected|reconnecting)
      if kill_listen; then
        echo "$(date '+%F %T') watchdog: ws_state=$ws_state 且无 not_connected_since，杀 listen(pid=$pid) 待重拉" >>"$LOG"
      fi
      exit 0
      ;;
  esac
  exit 0
fi

# health 过期或缺失
# health 记录的 pid 已死时直接拉起：pgrep -f 会匹配到含 bridge/listen 字样的
# 探查命令行（如 agent 的 exec 命令），把「进程不在」误判成「进程在但 pid 不可杀」
# 而无限等待（2026-12-19 06:05 实测卡死）。
if [ "$pid" -gt 0 ] && ! kill -0 "$pid" 2>/dev/null; then
  echo "$(date '+%F %T') watchdog: health 过期且记录 pid=$pid 已死，已拉起" >>"$LOG"
  BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
  exit 0
fi
if pgrep -f '[b]ridge .*listen' >/dev/null 2>&1; then
  if kill_listen; then
    echo "$(date '+%F %T') watchdog: health 过期($((now-upd))s)但进程在，杀 listen(pid=$pid) 待重拉" >>"$LOG"
    exit 0
  fi
  echo "$(date '+%F %T') watchdog: health 过期且进程在但 pid 不可杀，等待下一轮" >>"$LOG"
  exit 0
fi
echo "$(date '+%F %T') watchdog: listen 不在/假死，已拉起" >>"$LOG"
BRIDGE_BIN="$BRIDGE_BIN" BRIDGE_CONFIG="$CONFIG" BRIDGE_LOG="$LOG" nohup bash "$RUN_LISTEN" >/dev/null 2>&1 &
