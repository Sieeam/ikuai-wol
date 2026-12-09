#!/usr/bin/env python3
"""
构建爱快 docker 类型（manifest type "1"）的 .ipkg 插件包 —— 全程无需本机安装 Docker。

镜像 tar 结构完全对齐官方 ikuai-bypass 包（OCI blobs + 传统 docker save 兼容层）：
  blobs/sha256/<digest>   OCI blobs（config json + 未压缩 layer tar）
  index.json              OCI index
  oci-layout              OCI 布局标记
  manifest.json           传统 docker save 清单（docker load 优先读这里）
  repositories            传统仓库名映射

包结构（顶层目录 = 插件名）：
  manifest.json           type "1"（docker 应用，本地安装只认这个类型）
  readme / changelog
  docker_image.tar.gz     镜像（gzip 外壳，内部 layer 未压缩）
  app/docker-compose.yaml 与官方 ikuai-bypass 同构（ports 映射 + doc_app_default 桥接网络；
  爱快禁止 network_mode:host，WOL 广播经 MASQUERADE 后仍为局域网广播帧）
  app/.env                compose 变量默认值
  app/environment         容器环境变量
  app/option.json         爱快安装/设置页可编辑项
  log/{install.log,run.log}
  ui/ico/app.png

用法：
  python build_docker.py --arch amd64 --bin ../build/linux-amd64/ikuai-wol
  python build_docker.py --arch arm64 --bin ../build/linux-arm64/ikuai-wol
  python build_docker.py --verify ../dist/ikuai-wol-1.1.0-docker-x86_64.ipkg
"""
import argparse
import gzip
import hashlib
import io
import json
import os
import shutil
import sys
import tarfile
import time

# ---------------------------------------------------------------- 常量

APP_NAME = "ikuai-wol"
APP_VERSION = "1.3.2"
IMAGE_REF = f"{APP_NAME}:latest"          # manifest.json image / RepoTags / compose 三处必须一致
CONTAINERD_REF = f"docker.io/library/{IMAGE_REF}"
CONTAINER_PORT = 18080                    # Web 配置页端口（host 网络，即宿主端口）
GMT = "+0800"

DESCRIPTION = (
    "企业微信群 @机器人 或 小爱同学语音 远程开机（Wake-on-LAN）。企微走智能机器人长连接、"
    "小爱走巴法云 MQTT，均无需公网 IP / 域名 / 内网穿透；支持多设备，内置 Web 配置页。"
)

README_TMPL = """企微开机助手 ikuai-wol {version}（docker 版）

功能:
两种唤醒入口，都用爱快自带网络唤醒接口发包，不需要公网 IP：
  1) 企业微信群 @机器人 发「打开 设备名」
  2) 小爱同学语音「打开电脑」（经巴法云同步成米家插座）

访问:
安装后打开 http://<路由器IP>:{port}
首次使用在 Web 配置页:
  1. 在「设备表」登记要唤醒的电脑: 设备名称 + 有线网卡 MAC
  2. 在「全局设置」填写爱快管理地址/管理员账号/密码（唤醒必须走爱快接口，必填）
  3. 要用企微：填「机器人凭证」（企业微信后台 -> 机器人 -> Bot ID / Secret），保存后自动连接
  4. 要用小爱：「小爱同学（巴法云）」里勾选启用，填巴法云私钥 + 主题（如 diannao001）+ 唤醒设备名

小爱同学绑定（一次就好）:
  巴法云控制台 cloud.bemfa.com 注册 -> 新建主题 diannao001（后三位 001=插座 / 006=开关）
  -> 米家 App「我的 -> 其他平台设备 -> 添加 -> 巴法」输入巴法账号
  -> 设备同步后改名「电脑」-> 对小爱说「打开电脑」

说明:
- 唤醒复用爱快「高级应用 → 网络唤醒」同款接口，由路由器宿主直接发包，成功率最高
- 容器运行在 iKuai 的 doc_app_default 桥接网络，WebUI 端口由「设置」页 APP_PORT_WEB 映射（默认 {port}）
- 配置持久化在插件 data 目录（config.json），升级/重装不丢失
- 企微长连接 / 巴法云 MQTT 都由容器主动外连，无需公网 IP / 端口映射
"""

CHANGELOG = """v1.3.2
- Web 配置页端口改为绑定 0.0.0.0：原来 iKuai 会把 ${HOST_IP} 填成应用内网地址（172.18.20.1），
  只能走 http://172.18.20.1:18080；现在可以直接用路由器地址 http://192.168.1.1:18080 访问
  （两个地址都能用；爱快若拒绝该写法，退回 1.3.1 继续用 172.18.20.1 即可）

v1.3.1
- 小爱通道支持巴法 TCP 协议（bemfa.com:8344），新增「协议」选项：自动 / 仅 MQTT / 仅 TCP
  · 自动模式：MQTT 订阅被拒（常见于主题按 TCP 类型创建）时自动改用 TCP，并记住该选择
  · 订阅失败时的日志会明确提示「主题不存在 / 不属于该私钥 / 类型不符」
- 状态区显示当前实际使用的协议（MQTT / TCP）

v1.3.0
- 新增「小爱同学（巴法云）」语音开机通道：
  · 巴法云主题（后三位 001=插座 / 006=开关）同步到米家后，小爱说「打开电脑」即可；
  · 插件内置最小 MQTT 3.1.1 客户端（默认 TLS 9503，可切明文 9501），断线自动重连；
  · 收到 on 调爱快网络唤醒，3 秒后自动回弹 off，避免下次语音变成「关闭」；
  · 配置页新增「小爱同学（巴法云）」区块与在线状态，保存后热重载。

v1.2.5
- 唤醒回复尾语改为 Web 页面可配置：配置页新增「唤醒回复尾语」输入框，
  填了就固定用这句话，留空则用内置趣味文案轮换（环境变量 WOL_REPLY_TAIL 也可种子）

v1.2.4
- 唤醒成功回复文案优化：改为「✅ 已向（设备名）发出唤醒指令 / MAC / 请稍后 + 趣味尾语」，
  尾语按时间随机轮换（欢迎加班/能量注入/打工搭子上线等）

v1.2.3
- 日志面板默认「不自动刷新」（打开页面时加载一次，手动点「继续刷新」才实时滚动）
- 自动刷新间隔由 3 秒放宽到 10 秒（仍按需手动暂停/继续）
- 落盘日志上限由 512KB 提高到 1MB 滚动截断

v1.2.2
- 日志：新增「存储限制」与「清空」能力
  · 内存环形缓冲条数上限可配置（环境变量 WOL_LOG_MAX_LINES，默认 500 行）
  · 落盘日志文件自动滚动截断（上限截断，保留尾部）
  · Web 日志面板新增「清空日志」「暂停刷新」按钮，显示当前条数/上限
- 修复：日志面板「不停刷新/闪烁」——改为内容变化才重绘，新增手动暂停开关
  （原先每 3 秒全量重绘，连接反复重连时看起来一直在闪）

v1.2.1
- 修复：Web 配置页「保存」偶发卡死 —— 热重载改为异步换代，
  旧长连接不再阻塞保存请求返回（原先会等 90s 读超时/60s 重连退避）
- 移除 UDP 广播方案，唤醒统一走「爱快自带网络唤醒接口」，
  配置页不再需要广播地址/魔术包端口，爱快账号密码改为必填

v1.2.0
- 新增「爱快自带网络唤醒」通道：Web 配置页填入爱快管理员账号后，
  唤醒时调用爱快唤醒接口（/Action/login + wakeup wake_mac），由路由器宿主直接发包

v1.1.1
- 修复：移除被爱快禁止的 network_mode:host，改为 ports 映射 + doc_app_default 桥接网络
  （v1.1.0 容器无法启动的原因：爱快 compose 校验器拒绝 host 网络）

v1.1.0 (docker 版)
- 改为爱快 docker 应用格式（manifest type 1），本地安装兼容
- 镜像: scratch + CA 根证书 + 时区，约 7MB
- 企微智能机器人长连接（aibot_respond_msg + stream 回包）
- 多机器人多主体、多设备、Web 配置页、热重载
"""

COMPOSE = f"""services:
  {APP_NAME}:
    image: {IMAGE_REF}
    container_name: {APP_NAME}-${{NAME_NONCE}}
    deploy:
      resources:
        limits:
          cpus: ${{CPUS_LIMIT}}
          memory: ${{MEMORY_LIMIT}}
    restart: ${{RESTART}}
    ports:
      - ${{APP_PORT_WEB}}:{CONTAINER_PORT}
    volumes:
      - ./data/{APP_NAME}:/data
    env_file:
      - ./environment
    logging:
      driver: "json-file"
      options:
        max-size: "10m"
        max-file: "3"
    networks:
      - doc_app_default
    labels:
      createdBy: "iKuai WOL"

networks:
  doc_app_default:
    external: true
    name: doc_app_default
"""

DOT_ENV = """CPUS_LIMIT=0
MEMORY_LIMIT=0
HOST_IP=0.0.0.0
RESTART=always
APP_PORT_WEB={port}
"""

ENVIRONMENT = """TZ=Asia/Shanghai
WOL_BCAST={bcast}
WOL_PORT=9
WOL_BEMFA_ENABLE=0
WOL_BEMFA_UID=
WOL_BEMFA_TOPIC=
WOL_BEMFA_TARGET=
"""

OPTION_JSON = json.dumps([
    {
        "default": CONTAINER_PORT,
        "min": 1, "max": 65535,
        "attrname": "APP_PORT_WEB",
        "label": {"en": "WebUI Manager Port", "zh": "WebUI 管理端口"},
        "required": True, "scope": "config", "type": "integer",
    },
    {
        "default": "Asia/Shanghai",
        "attrname": "TZ",
        "label": {"en": "Timezone", "zh": "时区"},
        "required": True, "scope": "environment", "type": "string",
    },
    {
        "default": "192.168.1.255",
        "attrname": "WOL_BCAST",
        "label": {"en": "WOL Broadcast Address", "zh": "WOL 广播地址"},
        "required": True, "scope": "environment", "type": "string",
    },
    {
        "default": 9,
        "min": 1, "max": 65535,
        "attrname": "WOL_PORT",
        "label": {"en": "WOL UDP Port", "zh": "WOL UDP 端口"},
        "required": True, "scope": "environment", "type": "integer",
    },
], ensure_ascii=False, indent=2)


def app_manifest() -> str:
    return json.dumps({
        "name": APP_NAME,
        "version": APP_VERSION,
        "display_name": "开机助手（企微/小爱）",
        "image": IMAGE_REF,
        "description": DESCRIPTION,
        "type": "1",
        "maintainer": APP_NAME,
        "maintainer_url": "",
        "distributor": APP_NAME,
        "distributor_url": "",
        "requirements": {"memory": "64MB", "storage": "64MB", "os_min_version": "4.0.0"},
    }, ensure_ascii=False, indent=2)


# ---------------------------------------------------------------- 工具

def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def add_tar_entry(tf: tarfile.TarFile, name: str, data: bytes | None, mode: int,
                  mtime: int, is_dir: bool = False):
    info = tarfile.TarInfo(name)
    info.mode = mode
    info.uid = info.gid = 0
    info.uname = info.gname = "root"
    info.mtime = mtime
    if is_dir:
        info.type = tarfile.DIRTYPE
        info.size = 0
        tf.addfile(info)
    else:
        info.size = len(data)
        tf.addfile(info, io.BytesIO(data))


# ---------------------------------------------------------------- 镜像构建

def build_layer_tar(bin_path: str, ca_path: str, tz_path: str) -> bytes:
    """单层 rootfs：二进制 + CA 根证书 + 时区文件（uid/gid 0，目录 755 / 文件 644 / 二进制 755）"""
    now = int(time.time())
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as tf:
        for d in ["etc/", "etc/ssl/", "etc/ssl/certs/", "usr/", "usr/share/",
                  "usr/share/zoneinfo/", "usr/share/zoneinfo/Asia/"]:
            add_tar_entry(tf, d, None, 0o755, now, is_dir=True)
        with open(bin_path, "rb") as f:
            add_tar_entry(tf, "ikuai-wol", f.read(), 0o755, now)
        with open(ca_path, "rb") as f:
            add_tar_entry(tf, "etc/ssl/certs/ca-certificates.crt", f.read(), 0o644, now)
        with open(tz_path, "rb") as f:
            add_tar_entry(tf, "usr/share/zoneinfo/Asia/Shanghai", f.read(), 0o644, now)
    return buf.getvalue()


def build_image_tar_gz(layer: bytes, arch: str) -> bytes:
    """组装 docker save 兼容镜像包（OCI + 传统双格式），返回 gzip 后的 tar 字节"""
    now = int(time.time())
    diff_id = sha256_hex(layer)                       # 未压缩 layer 摘要（diff_id）
    layer_blob_name = f"blobs/sha256/{diff_id}"       # 与官方包一致：layer blob 未压缩存

    cfg = {
        "architecture": arch,
        "os": "linux",
        "config": {
            "Hostname": "", "Domainname": "", "User": "",
            "AttachStdin": False, "AttachStdout": False, "AttachStderr": False,
            "ExposedPorts": {f"{CONTAINER_PORT}/tcp": {}},
            "Tty": False, "OpenStdin": False, "StdinOnce": False,
            "Env": [
                "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
                "TZ=Asia/Shanghai",
            ],
            "Cmd": [],
            "Image": "",
            "Volumes": {"/data": {}},
            "WorkingDir": "/data",
            "Entrypoint": ["/ikuai-wol"],
            "OnBuild": None,
            "Labels": {"createdBy": "iKuai WOL"},
        },
        "container_config": {
            "Hostname": "", "Domainname": "", "User": "",
            "AttachStdin": False, "AttachStdout": False, "AttachStderr": False,
            "ExposedPorts": {f"{CONTAINER_PORT}/tcp": {}},
            "Tty": False, "OpenStdin": False, "StdinOnce": False,
            "Env": [
                "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
                "TZ=Asia/Shanghai",
            ],
            "Cmd": ["/ikuai-wol"],
            "Image": "",
            "Volumes": {"/data": {}},
            "WorkingDir": "/data",
            "Entrypoint": ["/ikuai-wol"],
            "OnBuild": None,
            "Labels": {"createdBy": "iKuai WOL"},
        },
        "created": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
        "docker_version": "packager-1.0",
        "history": [{"created": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
                     "created_by": "ikuai-wol docker packager (scratch + ca-certs + tzdata)"}],
        "rootfs": {"type": "layers", "diff_ids": [f"sha256:{diff_id}"]},
    }
    cfg_bytes = json.dumps(cfg, separators=(",", ":")).encode()
    cfg_digest = sha256_hex(cfg_bytes)
    cfg_name = f"blobs/sha256/{cfg_digest}"

    oci_manifest = {
        "schemaVersion": 2,
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {
            "mediaType": "application/vnd.oci.image.config.v1+json",
            "size": len(cfg_bytes), "digest": f"sha256:{cfg_digest}",
        },
        "layers": [{
            "mediaType": "application/vnd.oci.image.layer.v1.tar",
            "size": len(layer), "digest": f"sha256:{diff_id}",
        }],
    }
    oci_manifest_bytes = json.dumps(oci_manifest, separators=(",", ":")).encode()
    oci_manifest_digest = sha256_hex(oci_manifest_bytes)
    oci_manifest_name = f"blobs/sha256/{oci_manifest_digest}"

    legacy_manifest = json.dumps([{
        "Config": cfg_name,
        "RepoTags": [IMAGE_REF],
        "Layers": [layer_blob_name],
        "LayerSources": {
            f"sha256:{diff_id}": {
                "mediaType": "application/vnd.oci.image.layer.v1.tar",
                "size": len(layer), "digest": f"sha256:{diff_id}",
            }
        },
    }]).encode()

    index = json.dumps({
        "schemaVersion": 2,
        "mediaType": "application/vnd.oci.image.index.v1+json",
        "manifests": [{
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "digest": f"sha256:{oci_manifest_digest}",
            "size": len(oci_manifest_bytes),
            "annotations": {
                "io.containerd.image.name": CONTAINERD_REF,
                "org.opencontainers.image.ref.name": IMAGE_REF.split(":", 1)[1],
            },
        }],
    }).encode()

    oci_layout = b'{"imageLayoutVersion": "1.0.0"}'
    repositories = json.dumps({
        APP_NAME: {IMAGE_REF.split(":", 1)[1]: diff_id}
    }).encode()

    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as tf:
        for name, data in [
            ("oci-layout", oci_layout),
            ("index.json", index),
            ("manifest.json", legacy_manifest),
            ("repositories", repositories),
            (cfg_name, cfg_bytes),
            (oci_manifest_name, oci_manifest_bytes),
            (layer_blob_name, layer),
        ]:
            add_tar_entry(tf, name, data, 0o644, now)
    return gzip.compress(buf.getvalue(), compresslevel=9, mtime=now)


# ---------------------------------------------------------------- 包组装

def build_package(arch: str, bin_path: str, ca_path: str, tz_path: str,
                  ico_path: str, out_dir: str) -> str:
    layer = build_layer_tar(bin_path, ca_path, tz_path)
    image_gz = build_image_tar_gz(layer, arch)

    now = int(time.time())
    port, bcast = CONTAINER_PORT, "192.168.1.255"
    stage = os.path.join(out_dir, f"stage-{arch}", APP_NAME)
    if os.path.exists(os.path.dirname(stage)):
        shutil.rmtree(os.path.dirname(stage))
    os.makedirs(os.path.join(stage, "app"))
    os.makedirs(os.path.join(stage, "log"))
    os.makedirs(os.path.join(stage, "ui", "ico"))

    files = {
        "manifest.json": app_manifest().encode(),
        "readme": README_TMPL.format(version=APP_VERSION, port=port, bcast=bcast).encode(),
        "changelog": CHANGELOG.encode(),
        os.path.join("app", "docker-compose.yaml"): COMPOSE.encode(),
        os.path.join("app", ".env"): DOT_ENV.format(port=port).encode(),
        os.path.join("app", "environment"): ENVIRONMENT.format(bcast=bcast).encode(),
        os.path.join("app", "option.json"): OPTION_JSON.encode(),
        os.path.join("log", "install.log"): b"",
        os.path.join("log", "run.log"): b"",
    }
    for rel, data in files.items():
        with open(os.path.join(stage, rel.replace("/", os.sep)), "wb") as f:
            f.write(data)
    shutil.copyfile(ico_path, os.path.join(stage, "ui", "ico", "app.png"))
    with open(os.path.join(stage, "docker_image.tar.gz"), "wb") as f:
        f.write(image_gz)

    # 打 .ipkg：顶层目录条目在前，目录 755 / 文件 644
    out_ipkg = os.path.join(out_dir, f"{APP_NAME}-{APP_VERSION}-docker-x86_64.ipkg"
                            if arch == "amd64" else
                            f"{APP_NAME}-{APP_VERSION}-docker-arm64.ipkg")
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as tf:
        def add_dir(name):
            info = tarfile.TarInfo(name + "/")
            info.type = tarfile.DIRTYPE
            info.mode = 0o755
            info.mtime = now
            tf.addfile(info)

        def add_file(arcname, real):
            with open(real, "rb") as f:
                data = f.read()
            info = tarfile.TarInfo(arcname)
            info.size = len(data)
            info.mode = 0o755 if arcname.endswith(".png") is False and arcname == "manifest.json" else 0o644
            info.mtime = now
            tf.addfile(info, io.BytesIO(data))

        add_dir(APP_NAME)
        add_file(f"{APP_NAME}/manifest.json", os.path.join(stage, "manifest.json"))
        add_file(f"{APP_NAME}/changelog", os.path.join(stage, "changelog"))
        add_file(f"{APP_NAME}/readme", os.path.join(stage, "readme"))
        add_dir(f"{APP_NAME}/log")
        add_file(f"{APP_NAME}/log/install.log", os.path.join(stage, "log", "install.log"))
        add_file(f"{APP_NAME}/log/run.log", os.path.join(stage, "log", "run.log"))
        add_dir(f"{APP_NAME}/ui")
        add_dir(f"{APP_NAME}/ui/ico")
        add_file(f"{APP_NAME}/ui/ico/app.png", os.path.join(stage, "ui", "ico", "app.png"))
        add_file(f"{APP_NAME}/docker_image.tar.gz", os.path.join(stage, "docker_image.tar.gz"))
        add_dir(f"{APP_NAME}/app")
        add_file(f"{APP_NAME}/app/docker-compose.yaml", os.path.join(stage, "app", "docker-compose.yaml"))
        add_file(f"{APP_NAME}/app/.env", os.path.join(stage, "app", ".env"))
        add_file(f"{APP_NAME}/app/environment", os.path.join(stage, "app", "environment"))
        add_file(f"{APP_NAME}/app/option.json", os.path.join(stage, "app", "option.json"))
    with open(out_ipkg, "wb") as f:
        f.write(gzip.compress(buf.getvalue(), compresslevel=9, mtime=now))
    return out_ipkg


# ---------------------------------------------------------------- 校验

def verify_ipkg(path: str) -> bool:
    print(f"=== 校验 {os.path.basename(path)} ===")
    ok = True

    def fail(msg):
        nonlocal ok
        ok = False
        print(f"  ❌ {msg}")

    with open(path, "rb") as f:
        outer = tarfile.open(fileobj=io.BytesIO(gzip.decompress(f.read())), mode="r")
    names = outer.getnames()
    print(f"  包内 {len(names)} 个条目")

    # 1) 顶层结构与官方一致
    expect = {
        f"{APP_NAME}/manifest.json", f"{APP_NAME}/readme", f"{APP_NAME}/changelog",
        f"{APP_NAME}/docker_image.tar.gz",
        f"{APP_NAME}/app/docker-compose.yaml", f"{APP_NAME}/app/.env",
        f"{APP_NAME}/app/environment", f"{APP_NAME}/app/option.json",
        f"{APP_NAME}/log/install.log", f"{APP_NAME}/log/run.log",
        f"{APP_NAME}/ui/ico/app.png",
    }
    if not expect.issubset(set(names)):
        fail(f"缺少文件: {expect - set(names)}")
    top = {n.split("/")[0] for n in names}
    if top != {APP_NAME}:
        fail(f"顶层目录异常: {top}")

    def read_member(name: str) -> bytes:
        return outer.extractfile(name).read()

    # 2) manifest.json: type 必须 "1"，image 与 compose/RepoTags 一致
    mf = json.loads(read_member(f"{APP_NAME}/manifest.json"))
    if mf.get("type") != "1":
        fail(f'manifest type={mf.get("type")!r}，本地安装仅支持 "1"')
    if mf.get("image") != IMAGE_REF:
        fail(f'image={mf.get("image")!r} != {IMAGE_REF!r}')
    if mf.get("name") != APP_NAME or mf.get("version") != APP_VERSION:
        fail(f'name/version={mf.get("name")}/{mf.get("version")}')
    print(f'  manifest: type={mf["type"]} image={mf["image"]} v{mf["version"]}')

    # 3) compose: image 一致 + ports 映射 + doc_app_default 网络 + data 卷
    compose = read_member(f"{APP_NAME}/app/docker-compose.yaml").decode()
    for token in [f"image: {IMAGE_REF}",
                  f"${{APP_PORT_WEB}}:{CONTAINER_PORT}",
                  f"./data/{APP_NAME}:/data",
                  "doc_app_default",
                  "env_file"]:
        if token not in compose:
            fail(f"compose 缺少: {token}")
    if "network_mode" in compose:
        fail("compose 含被爱快禁止的 network_mode 指令")
    # 4) option/.env/environment 可解析
    opts = json.loads(read_member(f"{APP_NAME}/app/option.json"))
    if not isinstance(opts, list) or not opts:
        fail("option.json 不是非空数组")
    env_txt = read_member(f"{APP_NAME}/app/environment").decode()
    if "TZ=Asia/Shanghai" not in env_txt or "WOL_BCAST=" not in env_txt:
        fail("environment 缺少 TZ/WOL_BCAST")

    # 5) 镜像 tar：逐 blob 校验 sha256、config/rootfs/manifest 互相一致
    img_raw = gzip.decompress(read_member(f"{APP_NAME}/docker_image.tar.gz"))
    img = tarfile.open(fileobj=io.BytesIO(img_raw), mode="r")
    inames = img.getnames()
    for need in ["manifest.json", "index.json", "oci-layout", "repositories"]:
        if need not in inames:
            fail(f"镜像缺 {need}")
    blobs = {}
    for n in inames:
        if n.startswith("blobs/sha256/"):
            data = img.extractfile(n).read()
            actual = sha256_hex(data)
            if actual != os.path.basename(n):
                fail(f"blob 摘要不匹配: {n} 实际 sha256={actual}")
            blobs[n] = data
    print(f"  镜像: {len(inames)} 条目, {len(blobs)} 个 blob 全部 sha256 校验通过")

    legacy = json.loads(img.extractfile("manifest.json").read())[0]
    cfg_blob = img.extractfile(legacy["Config"]).read()
    cfgj = json.loads(cfg_blob)
    if legacy["RepoTags"] != [IMAGE_REF]:
        fail(f"RepoTags={legacy['RepoTags']}")
    # 期望架构从文件名推断（x86_64→amd64 / arm64→arm64），未知则信任包内值
    if "x86_64" in os.path.basename(path):
        arch = "amd64"
    elif "arm64" in os.path.basename(path):
        arch = "arm64"
    else:
        arch = cfgj.get("architecture", "amd64")
    if cfgj["architecture"] != arch:
        fail(f"镜像 architecture={cfgj['architecture']} != {arch}")
    if cfgj["config"]["Entrypoint"] != ["/ikuai-wol"]:
        fail("Entrypoint 错误")
    diff_ids = cfgj["rootfs"]["diff_ids"]
    layer_path = legacy["Layers"][0]
    layer_data = img.extractfile(layer_path).read()
    if diff_ids != [f"sha256:{sha256_hex(layer_data)}"]:
        fail("rootfs.diff_ids 与 layer 摘要不一致")
    if f"sha256:{sha256_hex(layer_data)}" != diff_ids[0]:
        pass
    # index / oci manifest 一致性
    index = json.loads(img.extractfile("index.json").read())
    im = index["manifests"][0]
    oci_m = json.loads(img.extractfile(
        f"blobs/sha256/{im['digest'].split(':')[1]}").read())
    if oci_m["config"]["digest"] != f"sha256:{sha256_hex(cfg_blob)}":
        fail("oci manifest config 摘要与 blob 不一致")
    if oci_m["layers"][0]["digest"] != f"sha256:{sha256_hex(layer_data)}":
        fail("oci manifest layer 摘要与 blob 不一致")
    repos = json.loads(img.extractfile("repositories").read())
    if repos.get(APP_NAME, {}).get("latest") is None:
        fail("repositories 结构异常")

    # 6) layer 内容：ELF 架构 + CA + 时区
    lt = tarfile.open(fileobj=io.BytesIO(layer_data), mode="r")
    lnames = lt.getnames()
    for need in ["ikuai-wol", "etc/ssl/certs/ca-certificates.crt",
                 "usr/share/zoneinfo/Asia/Shanghai"]:
        if need not in lnames:
            fail(f"layer 缺 {need}")
    elf = lt.extractfile("ikuai-wol").read(20)
    if elf[:4] != b"\x7fELF":
        fail("二进制不是 ELF")
    e_machine = elf[18] | (elf[19] << 8)
    want = 0x3E if arch == "amd64" else 0xB7
    if e_machine != want:
        fail(f"ELF e_machine={e_machine:#x}，期望 {want:#x} ({arch})")
    ca = lt.extractfile("etc/ssl/certs/ca-certificates.crt").read()
    if b"BEGIN CERTIFICATE" not in ca[:100]:
        fail("CA 证书内容异常")
    info_bin = lt.getmember("ikuai-wol")
    if info_bin.mode != 0o755 or info_bin.uid != 0:
        fail(f"二进制权限/属主异常: {oct(info_bin.mode)} uid={info_bin.uid}")
    print(f"  layer: ELF {arch} OK, CA {len(ca)//1024}KB OK, tzdata OK, perms OK")

    print(f"  {'✅ 全部通过' if ok else '❌ 存在问题'}")
    return ok


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--arch", choices=["amd64", "arm64"])
    ap.add_argument("--bin", help="linux 二进制路径")
    ap.add_argument("--ca", default=os.path.join(os.path.dirname(__file__), "_assets", "ca-certificates.crt"))
    ap.add_argument("--tz", default=os.path.join(os.path.dirname(__file__), "_assets", "Shanghai"))
    ap.add_argument("--ico", default=os.path.join(os.path.dirname(__file__), "..",
                                                  "packaging", "native", APP_NAME, "ui", "ico", "app.png"))
    ap.add_argument("--out", default=os.path.join(os.path.dirname(__file__), "..", "dist"))
    ap.add_argument("--verify", help="校验指定 ipkg 后退出")
    args = ap.parse_args()

    if args.verify:
        sys.exit(0 if verify_ipkg(args.verify) else 1)

    if not (args.arch and args.bin):
        ap.error("需要 --arch 与 --bin（或 --verify）")
    ipkg = build_package(args.arch, args.bin, args.ca, args.tz, args.ico, args.out)
    size = os.path.getsize(ipkg)
    with open(ipkg, "rb") as f:
        digest = hashlib.sha256(f.read()).hexdigest()
    print(f"✅ {ipkg}")
    print(f"   {size/1048576:.2f} MB  sha256={digest[:16]}…")


if __name__ == "__main__":
    main()
