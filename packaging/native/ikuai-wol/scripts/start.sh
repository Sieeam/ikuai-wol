#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
PKG_DIR=$(dirname "$SCRIPT_DIR")
BIN="$PKG_DIR/app/bin/ikuai-wol"
PIDFILE="$PKG_DIR/app/cache/ikuai-wol.pid"
RUN_LOG="$PKG_DIR/log/run.log"
CONF="$PKG_DIR/app/config.json"
STATUS="$PKG_DIR/app/cache/status.json"

log() {
  mkdir -p "$PKG_DIR/log"
  printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" >> "$RUN_LOG"
}

CR=$(printf '\r')

# 逐行解析 KEY=VALUE（不 source，避免值里的空格/特殊字符注入）
load_env_file() {
  [ -f "$1" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%"$CR"}
    case "$line" in
    '' | '#'*) continue ;;
    *=*) ;;
    *) continue ;;
    esac
    key=${line%%=*}
    value=${line#*=}
    case "$key" in
    '' | *[!A-Za-z0-9_]*) continue ;;
    esac
    export "$key=$value"
  done < "$1"
}

mkdir -p "$PKG_DIR/app/cache" "$PKG_DIR/log"
load_env_file "$PKG_DIR/app/.env"
load_env_file "$PKG_DIR/app/environment"

: "${APP_PORT_WEB:=18080}"

if [ ! -x "$BIN" ]; then
  log "二进制缺失或不可执行: $BIN"
  exit 1
fi

if [ -f "$PIDFILE" ]; then
  OLD_PID=$(cat "$PIDFILE" 2>/dev/null || true)
  if [ -n "$OLD_PID" ] && kill -0 "$OLD_PID" 2>/dev/null; then
    log "ikuai-wol 已在运行，pid=$OLD_PID"
    exit 0
  fi
  rm -f "$PIDFILE"
fi

# config.json 不存在时，二进制会用环境变量（.env 里的 WC_BOTS/WOL_TARGETS/WOL_BCAST/WOL_PORT）
# 构建初始配置；用户在 Web 配置页保存后，config.json 成为唯一事实来源。
log "启动 ikuai-wol: -c $CONF -listen :$APP_PORT_WEB"
"$BIN" -c "$CONF" -s "$STATUS" -listen ":$APP_PORT_WEB" >> "$RUN_LOG" 2>&1 &
PID=$!
printf '%s\n' "$PID" > "$PIDFILE"

sleep 1
if kill -0 "$PID" 2>/dev/null; then
  log "ikuai-wol 已启动，pid=$PID，配置页端口 $APP_PORT_WEB"
  exit 0
fi

rm -f "$PIDFILE"
log "ikuai-wol 启动失败（详见上方日志）"
exit 1
