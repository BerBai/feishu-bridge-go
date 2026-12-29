#!/usr/bin/env bash
# bridge-run-listen-version: 4
# Go 桥 listen 自重启：进程退出 10 秒后重拉；30 秒内快崩 5 次则等 5 分钟。
# 路径全部可覆盖，别家 pull 后照抄即可（2026-12-28 前写死小满目录，
# 照抄会指向别人的 config）：
#   BRIDGE_BIN     二进制，默认 <仓根>/bin/bridge（按脚本位置推导）
#   BRIDGE_CONFIG  配置，默认 ~/workspace/muse-feishu-bridge/config.yaml
#   BRIDGE_LOG     日志，默认 <config 所在目录>/data/listen-go.log
# 启动与每次 listen 退出都打日志（v3 起；v4 仅随 v0.2.6 同步标记，行为不变）：看门狗漏拉排查需要证据链，
# 静默循环出事时无从判断是循环死了还是退避中（2026-12-29 小二反馈）。
set -u
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(dirname "$SCRIPT_DIR")"
BRIDGE="${BRIDGE_BIN:-$REPO_ROOT/bin/bridge}"
CONFIG="${BRIDGE_CONFIG:-$HOME/workspace/muse-feishu-bridge/config.yaml}"
LOG="${BRIDGE_LOG:-$(dirname "$CONFIG")/data/listen-go.log}"
mkdir -p "$(dirname "$LOG")"
cd "$REPO_ROOT"
echo "$(date '+%F %T') run_listen: 循环启动 pid=$$ bridge=$BRIDGE" >>"$LOG"
fast=0
while true; do
  start=$(date +%s)
  "$BRIDGE" --config "$CONFIG" listen >>"$LOG" 2>&1
  code=$?
  end=$(date +%s)
  dur=$((end-start))
  echo "$(date '+%F %T') run_listen: listen 退出 code=$code dur=${dur}s" >>"$LOG"
  if [ "$dur" -lt 30 ]; then fast=$((fast+1)); else fast=0; fi
  if [ "$fast" -ge 5 ]; then echo "$(date '+%F %T') run_listen: 快崩 $fast 次，等 5 分钟" >>"$LOG"; sleep 300; fast=0; else sleep 10; fi
done
