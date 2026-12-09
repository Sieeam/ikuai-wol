#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
PKG_DIR=$(dirname "$SCRIPT_DIR")
BIN="$PKG_DIR/app/bin/ikuai-wol"
PIDFILE="$PKG_DIR/app/cache/ikuai-wol.pid"
RUN_LOG="$PKG_DIR/log/run.log"

log() {
  mkdir -p "$PKG_DIR/log"
  printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" >> "$RUN_LOG"
}

# 防止 pidfile 里的 PID 被系统回收后误杀别的进程
pid_belongs_to_us() {
  pid=$1
  [ -d "/proc/$pid" ] || return 1
  if [ -r "/proc/$pid/exe" ]; then
    exe=$(readlink -f "/proc/$pid/exe" 2>/dev/null || readlink "/proc/$pid/exe" 2>/dev/null || true)
    if [ -n "$exe" ] && [ "$exe" = "$BIN" ]; then
      return 0
    fi
  fi
  if [ -r "/proc/$pid/cmdline" ]; then
    cmdline=$(tr '\0' ' ' < "/proc/$pid/cmdline" 2>/dev/null || true)
    case "$cmdline" in
    "$BIN "* | "$BIN") return 0 ;;
    esac
  fi
  return 1
}

if [ ! -f "$PIDFILE" ]; then
  log "ikuai-wol 未在运行（无 pid 文件）"
  exit 0
fi

PID=$(cat "$PIDFILE" 2>/dev/null || true)
if [ -z "$PID" ] || ! kill -0 "$PID" 2>/dev/null; then
  rm -f "$PIDFILE"
  log "ikuai-wol 未在运行（清理过期 pid 文件）"
  exit 0
fi

if [ -d "/proc/$PID" ] && ! pid_belongs_to_us "$PID"; then
  rm -f "$PIDFILE"
  log "ikuai-wol 未在运行（pid 文件指向无关进程 pid=$PID，已清理）"
  exit 0
fi

log "停止 ikuai-wol，pid=$PID"
kill "$PID" 2>/dev/null || true

COUNT=0
while kill -0 "$PID" 2>/dev/null; do
  COUNT=$((COUNT + 1))
  if [ "$COUNT" -ge 10 ]; then
    log "TERM 后仍未退出，发送 KILL"
    kill -9 "$PID" 2>/dev/null || true
    break
  fi
  sleep 1
done

rm -f "$PIDFILE"
log "ikuai-wol 已停止"
