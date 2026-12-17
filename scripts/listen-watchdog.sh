#!/usr/bin/env bash
# Go 桥看门狗：health.json 新鲜度判活（>120s 假死），不在则拉起 run_listen
set -u
HEALTH="$HOME/workspace/muse-feishu-bridge/data/health.json"
LOG="$HOME/workspace/muse-feishu-bridge/data/listen-go.log"
now=$(date +%s)
fresh=0
if [ -f "$HEALTH" ]; then
  upd=$(python3 -c "import json;print(int(json.load(open('$HEALTH'))['updated_at']))" 2>/dev/null || echo 0)
  [ $((now-upd)) -le 120 ] && fresh=1
fi
if [ "$fresh" = 1 ]; then exit 0; fi
if pgrep -f '[r]un_listen.sh' >/dev/null 2>&1 && pgrep -f '[b]ridge .*listen' >/dev/null 2>&1; then
  echo "$(date '+%F %T') watchdog: health 过期但进程在，等待自愈" >>"$LOG"; exit 0
fi
echo "$(date '+%F %T') watchdog: listen 不在/假死，已拉起" >>"$LOG"
nohup bash "$HOME/workspace/feishu-bridge-go/scripts/run_listen.sh" >/dev/null 2>&1 &
