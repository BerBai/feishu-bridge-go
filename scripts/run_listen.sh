#!/usr/bin/env bash
# Go 桥 listen 自重启：进程退出 10 秒后重拉；30 秒内快崩 5 次则等 5 分钟
set -u
cd "$HOME/workspace/feishu-bridge-go"
BRIDGE="$HOME/workspace/feishu-bridge-go/bin/bridge"
CONFIG="$HOME/workspace/muse-feishu-bridge/config.yaml"
LOG="$HOME/workspace/muse-feishu-bridge/data/listen-go.log"
fast=0
while true; do
  start=$(date +%s)
  "$BRIDGE" --config "$CONFIG" listen >>"$LOG" 2>&1
  end=$(date +%s)
  dur=$((end-start))
  if [ "$dur" -lt 30 ]; then fast=$((fast+1)); else fast=0; fi
  if [ "$fast" -ge 5 ]; then echo "$(date '+%F %T') run_listen: 快崩 $fast 次，等 5 分钟" >>"$LOG"; sleep 300; fast=0; else sleep 10; fi
done
