#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
企业微信「智能机器人」→ Wake-on-LAN 远程开机（多主体并行版）

部署在 iKuai 路由器的 Docker 容器里，通过 WebSocket 长连接接收企业微信群消息，
收到「打开 办公电脑」等指令后向局域网广播 WOL 魔术包，唤醒电脑。

为什么用长连接：
  企业微信「智能机器人」API 模式支持 WebSocket 长连接（2026-05 上线），
  由容器主动连出去（wss://openws.work.weixin.qq.com），
  因此 **无需公网 IP、无需域名、无需内网穿透** —— 完美绕开 CGNAT。

多主体（多个企业微信主体共用同一台路由器）：
  官方限制：智能机器人只能加进「本企业内部群」，互联群 / 上下游群 / 外部群均不支持。
  因此要让 A、B 两个主体的同事都能用，必须在两个主体里各建一个机器人，
  再把两个机器人的凭证都填给本程序 —— 程序会同时挂两条长连接，
  设备表、指令、广播逻辑完全共用，谁的群里 @ 谁就用谁的机器人回。

环境变量（在 iKuai 容器配置里填）：
  WC_BOTS         多主体机器人列表，格式：id1|secret1;id2|secret2
                  分号分隔多个机器人，竖线分隔 Bot ID 与 Secret。
  WC_BOT_ID       单机器人模式（兼容旧配置），可与 WC_BOTS 并用。
  WC_BOT_SECRET   配合 WC_BOT_ID 使用。
  WOL_TARGETS     必填  设备表，格式：别名=MAC[@广播地址],别名=MAC
                        例：办公电脑=AA:BB:CC:DD:EE:FF,戴尔主机=11:22:33:44:55:66
                        @广播地址 可选，用于跨网段/端口隔离时单独指定。
  WOL_BCAST       可选  默认广播地址，默认 192.168.1.255（按你的 LAN 网段填）
  WOL_PORT        可选  魔术包端口，默认 9（老网卡可能只认 7）
  ALLOW_USERS     可选  允许触发的 userid，逗号分隔；不填=不限制（推荐靠「可见范围」控制）
  DEBUG           可选  设为 1 打印完整收发的 JSON

更推荐用配置文件（改设备表只需重启容器，不必重建）：
  挂载 /data/wol-config.json，内容形如
  {
    "bots":    "id1|secret1;id2|secret2",
    "targets": "办公电脑=AA:BB:CC:DD:EE:FF,戴尔主机=11:22:33:44:55:66",
    "bcast":   "192.168.1.255",
    "port":    9
  }
  优先级：配置文件 > 环境变量 > 默认值。也可用 WC_CONFIG 指定文件路径。

手动测试（不进容器也能验证 WOL 通不通）：
  python3 wecom_wol_bot.py --test 办公电脑
  python3 wecom_wol_bot.py --list           # 只看设备表 / 机器人解析结果
"""

import json
import os
import socket
import subprocess
import sys
import threading
import time
import uuid
from collections import namedtuple
from datetime import datetime, timedelta, timezone

websocket = None  # 由 ensure_websocket() 在运行时加载


# ---------------------------------------------------------------- 配置
#
# 优先级：配置文件 > 环境变量 > 默认值
#   配置文件默认查找 /data/wol-config.json（容器挂载）和脚本同目录的 wol-config.json，
#   也可用环境变量 WC_CONFIG 指定路径。
#   好处：以后增减电脑只改文件、重启容器即可，不用在路由器界面上重填一长串环境变量。

CFG_FILE_CANDIDATES = [
    "/data/wol-config.json",
    os.path.join(os.path.dirname(os.path.abspath(__file__)), "wol-config.json"),
]


def _load_cfg_file():
    explicit = os.environ.get("WC_CONFIG", "").strip()
    for path in ([explicit] if explicit else []) + CFG_FILE_CANDIDATES:
        if path and os.path.isfile(path):
            try:
                with open(path, "r", encoding="utf-8") as f:
                    data = json.load(f)
                if isinstance(data, dict):
                    return data, path
                print("[WARN] 配置文件 %s 顶层不是 JSON 对象，已忽略" % path)
            except Exception as e:
                print("[WARN] 配置文件 %s 解析失败：%s" % (path, e))
    return {}, None


CFG, CFG_PATH = _load_cfg_file()


def cfg_str(env_key, file_key, default=""):
    """取配置：配置文件优先，其次环境变量，最后默认值"""
    v = CFG.get(file_key)
    if isinstance(v, str) and v.strip():
        return v.strip()
    if isinstance(v, (list, tuple)):
        return ",".join(str(x).strip() for x in v)
    if isinstance(v, (int, float)):
        return str(v)
    return (os.environ.get(env_key) or default).strip()


WS_URL = cfg_str("WC_WS_URL", "ws_url", "wss://openws.work.weixin.qq.com")

BCAST = cfg_str("WOL_BCAST", "bcast", "192.168.1.255")
try:
    WOL_PORT = int(cfg_str("WOL_PORT", "port", "9"))
except ValueError:
    WOL_PORT = 9

DEBUG = cfg_str("DEBUG", "debug", "") in ("1", "true", "True", "yes")
ALLOW_USERS = [u.strip() for u in cfg_str("ALLOW_USERS", "allow_users", "").split(",") if u.strip()]

HEARTBEAT_SEC = 30          # 官方建议 30 秒
RECONNECT_MAX = 60          # 重连退避上限（秒）

TZ = timezone(timedelta(hours=8))

K_WAKE = ("开机", "唤醒", "启动", "打开", "开启",
          "wake", "wol", "power on", "poweron", "boot")
K_STATUS = ("状态", "在吗", "status", "ping", "在线")
K_HELP = ("帮助", "help", "菜单", "?", "？")
K_LIST = ("列表", "list", "设备")

# 指令里的礼貌/口语前缀，剥离后再匹配设备名
NOISE_PREFIX = ("帮我", "帮忙", "麻烦", "请", "给我", "把", "一下", "下", "的")


# ---------------------------------------------------------------- 工具

def log(msg, label=""):
    tag = ("[%s] " % label) if label else ""
    print("[%s] %s%s" % (datetime.now(TZ).strftime("%Y-%m-%d %H:%M:%S"), tag, msg), flush=True)


def ensure_websocket():
    """加载 websocket-client；容器里若缺失则自动 pip 安装（优先清华源）"""
    global websocket
    if websocket is not None:
        return websocket
    try:
        import websocket as _ws
        websocket = _ws
        return websocket
    except ImportError:
        pass

    log("未检测到 websocket-client，正在自动安装…")
    for mirror in ("https://pypi.tuna.tsinghua.edu.cn/simple", None):
        cmd = [sys.executable, "-m", "pip", "install", "--no-cache-dir",
               "--disable-pip-version-check", "websocket-client"]
        if mirror:
            cmd += ["-i", mirror, "--trusted-host", "pypi.tuna.tsinghua.edu.cn"]
        log("  执行: %s" % " ".join(cmd))
        try:
            subprocess.check_call(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT)
            import websocket as _ws
            websocket = _ws
            log("  ✅ 安装成功")
            return websocket
        except Exception as e:
            log("  ❌ 失败: %s" % e)
    raise SystemExit("无法安装 websocket-client。请在容器里手动执行: pip install websocket-client")


# ---- 机器人凭证：支持多主体 ----

def parse_bots(raw, legacy_id="", legacy_secret=""):
    """解析出 [(bot_id, secret), ...]；多机器人串优先，同时兼容单机器人写法"""
    bots = []
    for part in (raw or "").replace("\n", ";").split(";"):
        part = part.strip()
        if not part:
            continue
        for sep in ("|", ":", ","):
            if sep in part:
                bid, sec = part.split(sep, 1)
                bid, sec = bid.strip(), sec.strip()
                if bid and sec and (bid, sec) not in bots:
                    bots.append((bid, sec))
                break
        else:
            log("⚠️ 跳过格式不对的机器人配置片段：%s" % part[:24])

    if legacy_id and legacy_secret and (legacy_id, legacy_secret) not in bots:
        bots.append((legacy_id, legacy_secret))
    return bots


BOTS = parse_bots(cfg_str("WC_BOTS", "bots", ""),
                  legacy_id=cfg_str("WC_BOT_ID", "bot_id", ""),
                  legacy_secret=cfg_str("WC_BOT_SECRET", "bot_secret", ""))


# ---- 设备表 ----

Target = namedtuple("Target", "mac bcast")


def parse_targets(raw):
    """把 '办公电脑=AA:BB:..@192.168.1.255,戴尔主机=11:22:..' 解析成 {别名: Target}"""
    out = {}
    for item in raw.replace("\n", ",").split(","):
        item = item.strip()
        if not item or "=" not in item:
            continue
        name, rest = item.split("=", 1)
        name = name.strip()
        rest = rest.strip()
        bcast = None
        if "@" in rest:                      # 可选：为单台设备指定广播地址
            rest, bcast = rest.split("@", 1)
            rest, bcast = rest.strip(), bcast.strip()
        mac = rest.lower().replace("-", ":").replace(".", "").replace(" ", "")
        if name and mac:
            out[name] = Target(mac=mac, bcast=bcast or None)
    return out


TARGETS = parse_targets(cfg_str("WOL_TARGETS", "targets", ""))


def new_req_id():
    return uuid.uuid4().hex[:16]


def normalize_mac(mac):
    m = mac.lower().replace("-", "").replace(":", "").replace(".", "").replace(" ", "")
    if len(m) != 12:
        raise ValueError("MAC 长度不对：%s" % mac)
    int(m, 16)  # 非十六进制会抛错
    return ":".join(m[i:i + 2] for i in range(0, 12, 2))


def send_magic_packet(mac, bcast=None, port=None):
    """发送 WOL 魔术包：6 字节 0xFF + 目标 MAC 重复 16 次"""
    mac = normalize_mac(mac)
    payload = b"\xff" * 6 + bytes.fromhex(mac.replace(":", "")) * 16

    targets = []
    if bcast:
        targets.append(bcast)
    targets.append(BCAST)
    targets.append("255.255.255.255")

    ports = [port or WOL_PORT]
    if WOL_PORT != 7:
        ports.append(7)  # 老网卡常见备用端口

    sent, last_err = 0, None
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        for host in dict.fromkeys(targets):
            for p in dict.fromkeys(ports):
                try:
                    s.sendto(payload, (host, p))
                    sent += 1
                except OSError as e:
                    last_err = e
    finally:
        s.close()

    if sent == 0:
        raise OSError("魔术包一个都没发出去：%s" % last_err)
    return sent


# ---------------------------------------------------------------- 指令处理

def strip_at(text):
    """企微回调里 content 形如 '@机器人名 打开 办公电脑'，去掉开头的 @提及"""
    t = (text or "").strip()
    if t.startswith("@"):
        parts = t.split(None, 1)
        t = parts[1].strip() if len(parts) > 1 else ""
    return t


def clean_arg(s):
    """剥掉「帮我 / 一下 / 请 / 的」这类口语前缀，让 '帮我打开一下办公电脑' 也能命中"""
    s = s.strip().strip("：:，,。.!！?？").strip()
    changed = True
    while changed and s:
        changed = False
        for w in NOISE_PREFIX:
            if s.startswith(w) and len(s) > len(w):
                s = s[len(w):].strip()
                changed = True
                break
    return s.strip().strip("：: 的").strip()


def resolve_targets(arg):
    """返回 [(别名, Target), ...]；arg 为空且只有一台设备时直接用它"""
    if arg:
        if arg in TARGETS:                                   # 完全相等优先
            return [(arg, TARGETS[arg])]
        return [(n, t) for n, t in TARGETS.items()           # 否则模糊匹配（可能多台）
                if arg in n or n in arg]
    if len(TARGETS) == 1:
        return list(TARGETS.items())
    return []


def build_help():
    lines = ["**可用指令**", "", "`打开 设备名` —— 唤醒指定设备",
             "`打开` —— 唤醒（只登记了一台时可直接用）"]
    if TARGETS:
        lines.append("")
        lines.append("**已登记设备**")
        for name, tgt in TARGETS.items():
            lines.append("- %s —— `%s`" % (name, tgt.mac))
        lines.append("")
        lines.append("也支持：`开机` / `唤醒` / `启动` 等说法。")
    else:
        lines.append("")
        lines.append("⚠️ 还没登记设备，请检查容器里的 `WOL_TARGETS`。")
    lines += ["", "`状态` —— 查看机器人是否在线", "`帮助` —— 显示本菜单"]
    return "\n".join(lines)


def handle_command(text):
    """返回要回复给用户的 markdown 文本"""
    t = strip_at(text)
    low = t.lower()

    if not t:
        return build_help()

    if any(k in low for k in K_HELP):
        return build_help()

    if any(k in low for k in K_LIST):
        if not TARGETS:
            return "⚠️ 还没有登记任何设备，请检查容器里的 `WOL_TARGETS` 环境变量。"
        rows = ["**已登记设备**", ""]
        for name, tgt in TARGETS.items():
            rows.append("- %s —— `%s`" % (name, tgt.mac))
        return "\n".join(rows)

    if any(k in low for k in K_STATUS):
        return ("✅ 在线，随时可以唤醒。\n\n设备数：%d\n广播地址：`%s:%d`\n时间：%s"
                % (len(TARGETS), BCAST, WOL_PORT,
                   datetime.now(TZ).strftime("%Y-%m-%d %H:%M:%S")))

    hit = next((k for k in K_WAKE if k in low), None)
    if hit:
        arg = clean_arg(t.replace(hit, "", 1) if hit in t else t)

        picked = resolve_targets(arg)
        if not picked:
            if not TARGETS:
                return "⚠️ 没有登记任何设备，请检查容器里的 `WOL_TARGETS` 环境变量。"
            if arg:
                return "❓ 没找到设备「%s」。\n\n已登记：%s" % (arg, " / ".join(TARGETS.keys()))
            return ("请指定要唤醒哪台设备：\n\n"
                    + "\n".join("- `打开 %s`" % n for n in TARGETS))

        if len(picked) > 1 and arg:
            return ("匹配到多台设备，为安全起见没有全部唤醒：\n\n"
                    + "\n".join("- %s" % n for n, _ in picked)
                    + "\n\n请写明是哪一台，例如 `打开 %s`" % picked[0][0])

        lines = []
        for name, tgt in picked:
            try:
                n = send_magic_packet(tgt.mac, bcast=tgt.bcast)
                log("已发送魔术包 -> %s (%s)，共 %d 个" % (name, tgt.mac, n))
                lines.append("✅ 已向 **%s** 发出唤醒指令\n`%s`" % (name, tgt.mac))
            except Exception as e:
                log("发送失败 -> %s (%s): %s" % (name, tgt.mac, e))
                lines.append("❌ **%s** 唤醒失败：%s" % (name, e))

        lines.append("")
        lines.append("请等 30~60 秒。没反应的话依次检查：① 主板 BIOS 里 Wake-on-LAN 是否开启 "
                     "② 关机后网口灯是否还亮 ③ 网线是否插在正确的网口上。")
        return "\n".join(lines)

    return "没听懂 `%s`。\n\n%s" % (t, build_help())


# ---------------------------------------------------------------- 长连接

class WeComWolBot:
    """一个机器人 = 一条 WebSocket 长连接；多主体时并行跑多个实例"""

    def __init__(self, bot_id, secret, label=""):
        self.bot_id = bot_id
        self.secret = secret
        self.label = label
        self.ws = None
        self._lock = threading.Lock()
        self._stop = threading.Event()

    def log(self, msg):
        log(msg, self.label)

    def _send(self, obj):
        with self._lock:
            if self.ws is None:
                return False
            try:
                raw = json.dumps(obj, ensure_ascii=False)
                if DEBUG:
                    self.log(">> %s" % raw)
                self.ws.send(raw)
                return True
            except Exception as e:
                self.log("发送失败: %s" % e)
                return False

    def respond(self, req_id, content):
        """按官方协议回复用户消息。

        协议要点（官方《智能机器人长连接》文档）：
          - cmd 必须是 aibot_respond_msg；aibot_send_msg 是「主动推送」，不是回复
          - headers.req_id 必须**透传消息回调里的 req_id**，不能自己新生成
          - 长连接模式下回复固定用 stream 类型；一次性回复即 finish=True
          - 需在 5 秒内回复，否则回调超时
        """
        # 内容保守截断，避免超长被拒
        body = content.encode("utf-8")[:1900].decode("utf-8", "ignore")
        return self._send({
            "cmd": "aibot_respond_msg",
            "headers": {"req_id": req_id},
            "body": {
                "msgtype": "stream",
                "stream": {
                    "id": new_req_id(),
                    "finish": True,
                    "content": body,
                },
            },
        })

    def on_open(self, ws):
        self.log("WebSocket 已连接，发送订阅请求…")
        self._send({
            "cmd": "aibot_subscribe",
            "headers": {"req_id": new_req_id()},
            "body": {"bot_id": self.bot_id, "secret": self.secret},
        })

    def on_message(self, ws, raw):
        if DEBUG:
            self.log("<< %s" % raw)
        try:
            msg = json.loads(raw)
        except Exception:
            return

        cmd = msg.get("cmd")

        if not cmd:  # 订阅响应（无 cmd，只带 errcode）
            code = msg.get("errcode")
            if code == 0:
                self.log("✅ 订阅成功，开始接收消息")
            elif code is not None:
                self.log("❌ 订阅失败 errcode=%s errmsg=%s（检查 Bot ID / Secret）"
                         % (code, msg.get("errmsg")))
            return

        if cmd == "pong":
            return

        if cmd == "aibot_msg_callback":
            threading.Thread(target=self._on_user_msg, args=(msg,), daemon=True).start()

    def _on_user_msg(self, msg):
        body = msg.get("body") or {}
        user = (body.get("from") or {}).get("userid", "?")
        mtype = body.get("msgtype", "")
        chattype = body.get("chattype", "single")
        chat_id = body.get("chatid") or user
        # 回复时必须原样带回回调里的 req_id，否则服务端无法关联
        req_id = (msg.get("headers") or {}).get("req_id", "")

        if mtype != "text":
            self.log("忽略非文本消息 user=%s type=%s" % (user, mtype))
            self.respond(req_id, "目前只认文字指令哦，试试发 `打开`。")
            return

        if ALLOW_USERS and user not in ALLOW_USERS:
            self.log("拒绝未授权用户: %s" % user)
            self.respond(req_id, "没有权限。")
            return

        text = (body.get("text") or {}).get("content", "")
        self.log("收到指令 user=%s chat=%s type=%s content=%r" % (user, chat_id, chattype, text))

        try:
            answer = handle_command(text)
        except Exception as e:
            self.log("处理指令异常: %s" % e)
            answer = "处理时出错：%s" % e

        if not self.respond(req_id, answer):
            self.log("回复失败（连接可能已断）")

    def on_error(self, ws, err):
        self.log("连接错误: %s" % err)

    def on_close(self, ws, code, reason):
        self.log("连接关闭 code=%s reason=%s" % (code, reason))

    def _heartbeat(self):
        while not self._stop.is_set():
            self._stop.wait(HEARTBEAT_SEC)
            if self._stop.is_set():
                break
            self._send({"cmd": "ping", "headers": {"req_id": new_req_id()}})

    def run(self):
        threading.Thread(target=self._heartbeat, daemon=True).start()

        backoff = 1
        while True:
            try:
                self.log("正在连接 %s …" % WS_URL)
                self.ws = websocket.WebSocketApp(
                    WS_URL,
                    on_open=self.on_open,
                    on_message=self.on_message,
                    on_error=self.on_error,
                    on_close=self.on_close,
                )
                backoff = 1
                self.ws.run_forever(ping_interval=0)  # 心跳由应用层自己发 JSON ping
            except Exception as e:
                self.log("连接异常: %s" % e)
            finally:
                self.ws = None

            self.log("将在 %d 秒后重连…" % backoff)
            time.sleep(backoff)
            backoff = min(backoff * 2, RECONNECT_MAX)


# ---------------------------------------------------------------- 入口

def print_targets():
    if not TARGETS:
        print("(设备表为空)")
        return
    for n, t in TARGETS.items():
        print("  %-16s %s%s" % (n, t.mac, ("  @%s" % t.bcast) if t.bcast else ""))


def main():
    if "--list" in sys.argv:
        print("配置来源: %s" % (CFG_PATH or "(仅环境变量)"))
        print("设备表（%d 台）:" % len(TARGETS))
        print_targets()
        print("\n机器人（%d 个）:" % len(BOTS))
        for i, (bid, _) in enumerate(BOTS, 1):
            print("  bot%d  %s…" % (i, bid[:10]))
        return 0

    if "--test" in sys.argv:
        idx = sys.argv.index("--test")
        arg = sys.argv[idx + 1] if len(sys.argv) > idx + 1 else ""
        if not TARGETS:
            print("没读到 WOL_TARGETS 环境变量，无法测试。")
            print('用法示例: WOL_TARGETS="办公电脑=AA:BB:CC:DD:EE:FF" python3 %s --test 办公电脑' % sys.argv[0])
            return 1
        picked = resolve_targets(arg) or list(TARGETS.items())
        for name, tgt in picked:
            n = send_magic_packet(tgt.mac, bcast=tgt.bcast)
            print("✅ 已向 %s (%s) 发送 %d 个魔术包 -> %s:%d"
                  % (name, tgt.mac, n, tgt.bcast or BCAST, WOL_PORT))
        return 0

    log("=" * 60)
    log("企业微信 WOL 机器人启动")
    log("  配置来源: %s" % (CFG_PATH or "(仅环境变量)"))
    log("  长连接  : %s" % WS_URL)
    log("  机器人数: %d" % len(BOTS))
    for i, (bid, _) in enumerate(BOTS, 1):
        log("    bot%d -> %s…" % (i, bid[:10]))
    log("  设备数  : %d" % len(TARGETS))
    for n, t in TARGETS.items():
        log("    - %-14s -> %s%s" % (n, t.mac, ("  @%s" % t.bcast) if t.bcast else ""))
    log("  广播    : %s:%d" % (BCAST, WOL_PORT))
    log("  白名单  : %s" % (", ".join(ALLOW_USERS) if ALLOW_USERS else "(不限制)"))
    log("=" * 60)

    if not BOTS:
        log("❌ 未配置机器人凭证。请填 WC_BOTS（形如 id1|secret1;id2|secret2）"
            "或 WC_BOT_ID + WC_BOT_SECRET。")
        return 1
    if not TARGETS:
        log("⚠️ 未配置 WOL_TARGETS，收到指令时会提示无设备。")

    ensure_websocket()

    try:
        for i, (bid, sec) in enumerate(BOTS, 1):
            label = "bot%d" % i
            t = threading.Thread(target=WeComWolBot(bid, sec, label).run,
                                 name=label, daemon=True)
            t.start()
            log("已启动 %s 的长连接线程" % label)

        if len(BOTS) > 1:
            log("多主体模式：%d 条长连接并行运行中。" % len(BOTS))

        while True:
            time.sleep(3600)
    except KeyboardInterrupt:
        log("收到中断，退出。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
