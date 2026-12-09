#!/bin/sh
set -eu
SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
PKG_DIR=$(dirname "$SCRIPT_DIR")
INSTALL_LOG="$PKG_DIR/log/install.log"

mkdir -p "$PKG_DIR/log"
if [ -f "$PKG_DIR/app/bin/ikuai-wol" ]; then
  chmod 755 "$PKG_DIR/app/bin/ikuai-wol"
  printf '%s POST_INST completed\n' "$(date '+%Y-%m-%d %H:%M:%S')" >> "$INSTALL_LOG"
else
  printf '%s POST_INST warning: app/bin/ikuai-wol missing\n' "$(date '+%Y-%m-%d %H:%M:%S')" >> "$INSTALL_LOG"
fi
exit 0
