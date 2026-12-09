#!/bin/bash
# 企微开机助手（ikuai-wol）—— 服务脚本
#
# 爱快后台通过 /usr/ikuai/function/plugin_ikuai-wol 调用本脚本，
# 函数名即前端传的 action：start / stop / restart / show / set_auto_start /
#                        save_conf / wol_test / export_log / clear_log

[ -f /etc/ikcommon ] && . /etc/ikcommon
. /etc/mnt/plugins/configs/config.sh

PLUGIN_NAME=ikuai-wol
INSTALL_DIR=$EXT_PLUGIN_INSTALL_DIR/$PLUGIN_NAME
CONF_DIR=$EXT_PLUGIN_CONFIG_DIR/$PLUGIN_NAME
BIN=$INSTALL_DIR/bin/ikuai-wol
CONF=$CONF_DIR/config.json
STATUS=/tmp/ikuai-wol-status.json
PIDFILE=/tmp/ikuai-wol.pid
LOG=$EXT_PLUGIN_LOG_DIR/$PLUGIN_NAME.log

mkdir -p "$CONF_DIR" "$EXT_PLUGIN_LOG_DIR" 2>/dev/null

# ---- 兜底：若运行环境未提供爱快的 JSON 输出函数，自己实现一份 ----
if ! declare -f json_append >/dev/null 2>&1; then
    _json_result=""
    json_append() {
        local spec="$2" key="${2%%:*}" type="${2##*:}"
        local val
        eval "val=\"\$$key\""
        case "$type" in
            int) _json_result="${_json_result:+$_json_result,}\"$key\":${val:-0}" ;;
            *)   _json_result="${_json_result:+$_json_result,}\"$key\":\"${val}\"" ;;
        esac
    }
    Show() {
        echo "{\"Result\":0,\"Data\":{${_json_result}}}"
    }
fi

is_running() {
    pidof ikuai-wol >/dev/null 2>&1
}

# ---------------------------------------------------------------- 服务控制

start_service()
{
    if is_running; then
        echo "服务已在运行"
        return 0
    fi
    [ -x "$BIN" ] || {
        echo "程序不存在，请重新安装插件"
        return 1
    }
    [ -f "$CONF" ] || cp -f "$INSTALL_DIR/config.example.json" "$CONF" 2>/dev/null

    # 单实例：清掉可能残留的旧进程
    killall -9 ikuai-wol >/dev/null 2>&1
    rm -f "$STATUS"

    echo "===== $(date '+%Y-%m-%d %H:%M:%S') 启动 =====" >>"$LOG"
    nohup "$BIN" -c "$CONF" -s "$STATUS" >>"$LOG" 2>&1 &
    pidof ikuai-wol >"$PIDFILE" 2>/dev/null

    local i=0
    while [ $i -lt 5 ]; do
        sleep 1
        is_running && break
        i=$((i+1))
    done

    if is_running; then
        echo "启动成功"
        return 0
    fi
    echo "启动失败，请查看日志"
    return 1
}

stop_service()
{
    is_running || {
        rm -f "$PIDFILE"
        return 0
    }
    kill $(pidof ikuai-wol) >/dev/null 2>&1
    local i=0
    while [ $i -lt 10 ]; do
        sleep 1
        is_running || break
        i=$((i+1))
    done
    if is_running; then
        killall -9 ikuai-wol >/dev/null 2>&1
    fi
    rm -f "$PIDFILE"
    echo "===== $(date '+%Y-%m-%d %H:%M:%S') 已停止 =====" >>"$LOG"
    return 0
}

start() { start_service; }
stop()  { stop_service; }

restart()
{
    stop_service
    sleep 1
    start_service
}

# ---------------------------------------------------------------- 状态

show()
{
    local status=0
    is_running && status=1
    [ -f /tmp/iktmp/plugins/${PLUGIN_NAME}_installed ] || status=2

    local autostart=0
    [ -f "$CONF_DIR/autostart" ] && autostart=1

    local confStatus=0
    [ -f "$CONF" ] && confStatus=1

    local version="" bots_total=0 bots_ok=0 targets=0 msg_count=0 wake_count=0 uptime=0
    local bcast="" port="" last_error="" conf_b64=""
    [ -x "$BIN" ] && version=$("$BIN" -version 2>/dev/null | awk '{print $2}')

    if [ -f "$CONF" ]; then
        bcast=$(sed -n 's/.*"bcast"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$CONF" | head -1)
        port=$(sed -n 's/.*"port"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$CONF" | head -1)
        targets=$(grep -o '"mac"' "$CONF" 2>/dev/null | wc -l | tr -d ' ')
        # 把配置原文 base64 回传给前端填充表单（避免 JSON 转义问题）
        conf_b64=$(base64 "$CONF" 2>/dev/null | tr -d '\n')
    fi

    if [ -f "$STATUS" ]; then
        bots_total=$(sed -n 's/.*"bots_total"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$STATUS" | head -1)
        bots_ok=$(sed -n 's/.*"bots_subscribed"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$STATUS" | head -1)
        msg_count=$(sed -n 's/.*"msg_count"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$STATUS" | head -1)
        wake_count=$(sed -n 's/.*"wake_count"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$STATUS" | head -1)
        uptime=$(sed -n 's/.*"uptime_sec"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1/p' "$STATUS" | head -1)
        last_error=$(sed -n 's/.*"last_error"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$STATUS" | head -1)
    fi

    json_append __json_result__ status:int
    json_append __json_result__ autostart:int
    json_append __json_result__ confStatus:int
    json_append __json_result__ version:str
    json_append __json_result__ bots_total:int
    json_append __json_result__ bots_ok:int
    json_append __json_result__ targets:int
    json_append __json_result__ msg_count:int
    json_append __json_result__ wake_count:int
    json_append __json_result__ uptime:int
    json_append __json_result__ bcast:str
    json_append __json_result__ port:str
    json_append __json_result__ last_error:str
    json_append __json_result__ conf_b64:str
}

# ---------------------------------------------------------------- 开机自启

set_auto_start()
{
    if [ "$autostart" = "true" ]; then
        touch "$CONF_DIR/autostart"
        echo "已开启开机自启"
    else
        rm -f "$CONF_DIR/autostart"
        echo "已关闭开机自启"
    fi
    return 0
}

# ---------------------------------------------------------------- 配置保存

save_conf()
{
    if [ -z "$conf_b64" ]; then
        echo "没有收到配置内容"
        return 1
    fi

    local tmp=/tmp/ikuai-wol-config.$$
    echo "$conf_b64" | base64 -d >"$tmp" 2>/dev/null || {
        echo "配置解码失败"
        rm -f "$tmp"
        return 1
    }

    # 校验：能被程序正确加载（含 MAC 格式校验）
    if ! "$BIN" -c "$tmp" -list >/dev/null 2>&1; then
        echo "配置不合法：JSON 格式或 MAC 地址有误，未保存"
        rm -f "$tmp"
        return 1
    fi

    mv -f "$tmp" "$CONF"

    # 运行中则重启使配置生效
    if is_running; then
        stop_service >/dev/null 2>&1
        start_service >/dev/null 2>&1
        echo "配置已保存并重启服务"
    else
        echo "配置已保存"
    fi
    return 0
}

# ---------------------------------------------------------------- 测试发包

wol_test()
{
    if [ -z "$test_target" ]; then
        echo "请指定要测试的设备"
        return 1
    fi
    local out
    out=$("$BIN" -c "$CONF" -test "$test_target" 2>&1)
    echo "$out" >>"$LOG"

    if echo "$out" | grep -q '"ok":true'; then
        test_result="✅ 魔术包已发出，请观察电脑是否启动（30~60 秒）"
    else
        test_result="❌ 发送失败：$out"
    fi
    json_append __json_result__ test_result:str
}

# ---------------------------------------------------------------- 日志

export_log()
{
    mkdir -p /tmp/iktmp/export 2>/dev/null
    [ -f "$LOG" ] || echo "(暂无日志)" >"$LOG"
    cp -f "$LOG" /tmp/iktmp/export/${PLUGIN_NAME}.log 2>/dev/null
    echo "日志已导出"
}

clear_log()
{
    : >"$LOG" 2>/dev/null
    echo "日志已清空"
}
