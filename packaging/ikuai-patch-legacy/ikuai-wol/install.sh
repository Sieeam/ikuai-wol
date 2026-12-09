#!/bin/bash
# 企微开机助手（ikuai-wol）—— 安装 / 卸载钩子
#
# 爱快应用市场在以下时机调用：
#   install.sh new   | upgrade | reinstall | boot
#   uninstall.sh（指向本文件的软链）

BASH_SOURCE=$0
INSTALL_DIR="$(cd "$(dirname "$0")" && pwd)"
PLUGIN_NAME="ikuai-wol"

chmod +x "$INSTALL_DIR"/script/* 2>/dev/null
chmod +x "$INSTALL_DIR"/bin/* 2>/dev/null

. /etc/mnt/plugins/configs/config.sh
. /etc/release 2>/dev/null

CONF_DIR=$EXT_PLUGIN_CONFIG_DIR/$PLUGIN_NAME
CONF=$CONF_DIR/config.json

debug() {
    debuglog=$( [ -s /tmp/debug_on ] && cat /tmp/debug_on || echo -n /tmp/debug.log )
    if [ "$1" = "clear" ]; then
        rm -f "$debuglog"
        return
    fi
    if [ -f /tmp/debug_on ]; then
        echo "[$(date +'%Y%m%d %H:%M:%S')]: ikuai-wol> $1" >>"$debuglog"
    fi
}

install()
{
    # 安装类型: new=新装; upgrade=保留配置更新; reinstall=不保留配置更新; boot=开机
    type=$1
    rm -f /tmp/iktmp/plugins/${PLUGIN_NAME}_installed

    # ---- 通用安装项：网页目录 + 服务脚本软链 ----
    rm -rf /usr/ikuai/www/plugins/$PLUGIN_NAME
    ln -sf "$INSTALL_DIR/html" /usr/ikuai/www/plugins/$PLUGIN_NAME

    rm -f /usr/ikuai/function/plugin_$PLUGIN_NAME
    ln -sf "$INSTALL_DIR/script/service.sh" /usr/ikuai/function/plugin_$PLUGIN_NAME

    ln -sf ./install.sh "$INSTALL_DIR/uninstall.sh"

    debug "开始安装插件 $PLUGIN_NAME，类型: $type"

    # ---- 升级/重装前先停服务 ----
    if [ "$type" = "upgrade" -o "$type" = "reinstall" ]; then
        /usr/ikuai/function/plugin_$PLUGIN_NAME stop >/dev/null 2>&1
    fi

    # ---- 重装 = 清空配置 ----
    if [ "$type" = "reinstall" ]; then
        rm -rf "$CONF_DIR"
    fi

    # ---- 初始化配置目录 ----
    mkdir -p "$CONF_DIR"
    if [ ! -f "$CONF" ] && [ -f "$INSTALL_DIR/config.example.json" ]; then
        cp -f "$INSTALL_DIR/config.example.json" "$CONF"
    fi

    chmod +x "$INSTALL_DIR/bin/ikuai-wol" 2>/dev/null

    # ---- 之前开了开机自启的，升级后自动拉起 ----
    if [ -f "$CONF_DIR/autostart" ]; then
        /usr/ikuai/function/plugin_$PLUGIN_NAME start >/dev/null 2>&1
    fi

    touch /tmp/iktmp/plugins/${PLUGIN_NAME}_installed
    debug "插件 $PLUGIN_NAME 安装完成"
}

uninstall()
{
    /usr/ikuai/function/plugin_$PLUGIN_NAME stop >/dev/null 2>&1
    rm -f /tmp/iktmp/plugins/${PLUGIN_NAME}_installed

    # ---- 通用卸载项 ----
    rm -rf "$INSTALL_DIR"
    rm -rf /usr/ikuai/www/plugins/$PLUGIN_NAME
    rm -rf "$CONF_DIR"
    rm -f "$EXT_PLUGIN_IPK_DIR/$PLUGIN_NAME.ipk"
    rm -f "$EXT_PLUGIN_LOG_DIR/$PLUGIN_NAME.log"
    rm -f /usr/ikuai/function/plugin_$PLUGIN_NAME
    rm -f /tmp/ikuai-wol-status.json /tmp/ikuai-wol.pid
}

procname=$(basename "$BASH_SOURCE")
if [ "$procname" = "install.sh" ]; then
    install ${1-boot}
elif [ "$procname" = "uninstall.sh" ]; then
    uninstall
fi
