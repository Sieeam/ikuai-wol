# 开机助手 · ikuai-wol

> 爱快（iKuai）路由器的 **Docker 应用插件**：在企业微信群里 @机器人，或对小爱同学说一句「打开电脑」，办公室的机器就开机。**不需要公网 IP、不需要域名、不需要内网穿透、不需要云服务器。**

<p>
<img alt="version" src="https://img.shields.io/badge/version-1.3.2-blue">
<img alt="platform" src="https://img.shields.io/badge/iKuai-V4%20(4.0.310)-orange">
<img alt="arch" src="https://img.shields.io/badge/arch-amd64%20%7C%20arm64-lightgrey">
<img alt="license" src="https://img.shields.io/badge/license-MIT-green">
<img alt="tests" src="https://github.com/Sieeam/ikuai-wol/actions/workflows/tests.yml/badge.svg">
</p>

---

## 能用它做什么

| 你想干的事 | 怎么做 | 发生什么 |
| --- | --- | --- |
| 在群里开办公室电脑 | `@企微开机助手 开一下戴尔` | 插件调爱快的唤醒接口发魔术包，机器上电，群里回执结果 |
| 一句话语音开机 | 对小米音箱说「打开电脑」 | 走巴法云，本插件在米家里伪装成一个插座，说「开」就发唤醒 |
| 看看有哪几台机器 | `@企微开机助手 设备` | 返回设备清单、别称和 MAC |
| 确认刚才开没开成 | `@企微开机助手 状态` | 返回最近一次唤醒的时间、目标与接口返回码 |
| 换端口、换凭证、加机器 | 打开内置 Web 配置页改 | 保存即热重载，不用重装应用 |
| 家里和公司各一台路由器 | 两边各装一个包，配置互相独立 | 同一个机器人可以对接多个主体，指令按前缀区分 |

不需要公网 IP、域名、内网穿透或云服务器 —— 机器人走的是**主动出站**的长连接，路由器在内网也能收指令。

## 一条命令装好

前提：爱快 V4，且已装好 Docker 模块（应用中心 → Docker）。

```bash
# 在爱快上 SSH 执行；x86 机器用 x86_64，ARM 机器把文件名换成 arm64
curl -fL -o /tmp/ikuai-wol.ipkg \
  https://github.com/Sieeam/ikuai-wol/releases/latest/download/ikuai-wol-docker-x86_64.ipkg
```

也可以手动下载后在网页上传：**应用工具 → 应用管理 → 应用市场 → 本地安装**。

装完打开 `http://<路由器IP>:18080`，只填三样就能用：设备表（别称 + MAC）、企业微信机器人、爱快管理员账号。细节见[第一章](#一安装2-分钟)与[第二章](#二配置都在内置-web-页完成)。

---

## 目录

- [能用它做什么](#能用它做什么)
- [一条命令装好](#一条命令装好)
- [它是怎么跑起来的](#它是怎么跑起来的)
- [两种唤醒入口](#两种唤醒入口)
- [一、安装](#一安装2-分钟)
- [二、配置](#二配置都在内置-web-页完成)
- [三、群里用法](#三群里用法)
- [四、小爱同学语音开机](#四小爱同学语音开机巴法云)
- [五、被唤醒电脑的必要设置](#五被唤醒电脑的必要设置唤不醒-90-是这里)
- [六、多机部署](#六多机部署家里--公司)
- [七、常见问题](#七常见问题)
- [八、开发 / 打包](#八开发--打包)
- [九、仓库结构](#九仓库结构)
- [十、安全提示](#十安全提示)
- [License](#license)

---

## 它是怎么跑起来的

```
   企业微信群 @开机助手          小爱同学「打开电脑」
            │                          │
            │ WSS 长连接               │ 巴法云 MQTT / TCP
            ▼                          ▼
   ┌───────────────────────────────────────────┐
   │  爱快 Docker 应用（约 7MB 镜像）            │
   │  scratch + Go 静态二进制 + 内置 Web 配置页  │
   └───────────────────────────────────────────┘
            │ 调用爱快「高级应用 → 网络唤醒」同款接口
            │ POST /Action/login → wakeup / wake_mac
            ▼
        电脑开机（Wake-on-LAN）
```

两个关键设计，都是为了绕开「家里 / 办公室通常是 CGNAT、没有公网 IPv4」这个现实：

| 卡点 | 绕开方式 |
|---|---|
| 无公网 IP，外网进不来 | **长连接**：由路由器主动连出去（`wss://openws.work.weixin.qq.com`），不需要外网连入 |
| 容器里发 WOL 广播包到不了局域网 | **不自己发包**，改调爱快宿主的网络唤醒接口，由路由器本体发魔术包 |

后者是实测出来的：容器在 `doc_app_default` 桥接网络里发出的定向广播会被宿主转发层丢弃
（Linux 默认 `bc_forwarding=0`），而爱快自带唤醒有效 —— 那就直接借它的手。

> 早期版本用 Python 独立容器 + 自己发 UDP 魔术包，见 [`legacy/python-wecom-wol/`](legacy/python-wecom-wol/)，已不再维护。

---

## 两种唤醒入口

| 入口 | 说什么 | 通道 |
|---|---|---|
| 企业微信 | 群里 `@开机助手 打开 办公电脑` | 智能机器人 WebSocket 长连接（支持多主体多机器人并行） |
| 小爱同学 | 「打开电脑」 | 巴法云把电脑伪装成米家插座，插件订阅 MQTT / TCP 主题 |

两个通道可以同时开，共用同一份设备表和唤醒逻辑。

**功能一览**

- 多企业微信主体：`N 个 Bot ID/Secret` → N 条长连接并行，设备表共用（企微限制「智能机器人只能进本企业内部群」，所以每个主体各建一个机器人）
- 多设备：一台电脑一行，群里叫名字即可；匹配到多台会**拒绝执行**并让你指明，避免误开别人电脑
- 口语容错：`打开 / 开机 / 唤醒 / 启动` 都认，「帮我打开一下办公电脑」也能命中
- Web 配置页：保存即热重载，不用重启容器；改设备表不用重建
- 状态与日志：长连接状态、收发计数、实时日志（可暂停 / 清空 / 下载）
- 可选白名单、可选配置页访问令牌

---

## 一、安装（2 分钟）

1. 爱快后台 → **应用工具 → 应用管理 → 应用市场 → 本地安装**
2. 上传对应架构的包：`ikuai-wol-<版本>-docker-x86_64.ipkg`（x86 机器）或 `...-docker-arm64.ipkg`
3. 需要先装好 **Docker 模块**（应用中心 → Docker）；安装时固件会自动 `docker load` 镜像并按 compose 启动
4. 安装后应用卡片出现「**企微开机助手**」

> ⚠️ 只接受 **docker 应用包**（`manifest.json` 里 `type` 为 `"1"`）。
> 早期 iKuaiPatch 风格包和原生市场包（type `"0"`）会被固件拒绝，报「manifest.json type仅支持docker应用」。

包内结构（与官方 `ikuai-bypass` docker 包逐文件对齐）：

```
ikuai-wol/
├── manifest.json           type "1"
├── docker_image.tar.gz     镜像（OCI + legacy 双格式）
├── app/
│   ├── docker-compose.yaml
│   ├── .env
│   ├── environment
│   └── option.json
├── log/{install.log,run.log}
└── ui/ico/app.png
```

## 二、配置（都在内置 Web 页完成）

浏览器访问 `http://<路由器IP>:18080`（端口可在应用「设置」里改 `APP_PORT_WEB`）。

| 区块 | 填什么 |
|---|---|
| 🤖 机器人凭证 | 每个企业微信主体一行：备注 / Bot ID / Secret。企微 → 工作台 → **智能机器人** → 创建 → 底部「**API 模式创建**」→ 选「**使用长连接**」→ 复制（**Secret 只显示一次**） |
| 💻 设备表 | 每台电脑一行：设备名称（群里叫的名字，如 `办公电脑`）+ **有线网卡 MAC**；「测试」按钮可单台发包验证 |
| ⚙️ 全局设置 | 爱快管理地址 / 管理员账号 / 密码（**唤醒必填**）、默认广播地址、端口、白名单、配置页访问令牌 |
| 🗣 小爱同学（巴法云） | 勾选启用 + 巴法云私钥 + 主题（如 `diannao001`）+ 收到 `on` 时唤醒哪台设备 |
| 📊 📜 状态与日志 | 长连接状态、收到指令数、成功唤醒数、实时日志 |

点「**保存并应用**」→ 长连接**自动重建，无需重启**。状态区出现绿色「已订阅」即上线。
再把机器人**拉进办公室的群**（群设置 → 添加成员 → 智能机器人）就能用了。

> 应用「设置」页的 4 项（WebUI 端口 / 时区 / WOL 广播地址 / WOL 端口）仅**首次安装时作种子**，
> 之后一律以 Web 配置页为准（配置存在 `/data/config.json`，升级不丢）。

也可以用环境变量初始化（见 `src/config.go` 的 `SeedFromEnv`）：

```bash
WC_BOTS=备注A|BotID1|Secret1;备注B|BotID2|Secret2
WOL_TARGETS=办公电脑=AA:BB:CC:DD:EE:FF,戴尔主机=11:22:33:44:55:66
WOL_IKUAI_URL=https://192.168.1.1
WOL_IKUAI_USER=admin
WOL_IKUAI_PASS=******
```

## 三、群里用法

```
@开机助手 打开 办公电脑     ← 唤醒指定设备
@开机助手 状态            ← 在线状态 + 设备清单
@开机助手 帮助            ← 指令菜单
```

「打开 / 开机 / 唤醒 / 启动」都认识；「帮我打开一下办公电脑」这种口语也能命中。
匹配到多台时会列出来让你指明，不会误开别人电脑。

> 群聊里机器人只能收到 `text` / `mixed` 消息，且**必须 @ 它**；群里正常聊天它看不到（企微限制）。
> 一台机器人同时只能有一条长连接，后连的会踢掉先连的。

## 四、小爱同学语音开机（巴法云）

不需要公网 IP：巴法云把主题伪装成米家的「其他平台设备」，小爱就能像控制插座一样控制它。

1. [巴法云](https://cloud.bemfa.com) 注册 → 控制台复制**私钥** → 新建主题 `diannao001`
   （主题名后三位决定类型：`001` 插座、`006` 开关；其他后缀不会同步到米家）
2. 米家 App → 我的 → **其他平台设备** → 添加 → 找到「**巴法**」→ 登录巴法账号
3. 设备同步后改名「电脑」→ 对任意小爱说「**打开电脑**」
   （若小爱把它当闲聊，就改名「电脑插座」，或在「小爱训练」里把「打开电脑」映射过去）
4. 插件 Web 页 →「小爱同学（巴法云）」→ 勾选启用 → 填私钥、主题、唤醒设备 → 保存
5. 状态显示「已连接」后，可用「模拟小爱开机」按钮单测

协议：MQTT 3.1.1，默认 `bemfa.com:9503`（TLS），可在高级里改 `9501`（明文）；
若主题是按 TCP 类型创建的，协议选「自动」会自动回落到 `bemfa.com:8344`。
收到 `on` → 调爱快唤醒 → 3 秒后向 `主题/set` 发 `off`，让米家开关回弹，避免下次语音变成「关闭」。

## 五、被唤醒电脑的必要设置（唤不醒 90% 是这里）

- **华硕**：BIOS → Advanced → APM Configuration → 开 `Power On By PCI-E`，**关 `ErP Ready`**
- **戴尔**：BIOS → Power Management → `Wake on LAN = LAN Only`，**关 `Deep Sleep Control`**（戴尔最大坑）
- **Windows**：管理员终端 `powercfg /h off`，重启一次（关快速启动）
- **网卡**：设备管理器 → 以太网卡属性 → 电源管理：勾「允许此设备唤醒」+「只允许幻数据包唤醒」；
  高级：`Wake on Magic Packet = Enabled`、`Energy Efficient Ethernet = Disabled`
- 必须**插网线**；无线网卡 WOL 基本不可用

Windows 端一键搞定上面三项：编译 [`tools/wol-pc-setup`](tools/wol-pc-setup)（双击运行、自动提权）：

```bash
cd tools/wol-pc-setup && go build -o wol-pc-setup.exe .
```

详细的图文清单见 [docs/WOL-开机设置-华硕戴尔.md](docs/WOL-开机设置-华硕戴尔.md)，可直接转发给同事。

## 六、多机部署（家里 + 公司）

同一个 ipkg 装到多台路由器，**各自在 Web 页填各自的设备表**即可。
机器人凭证可以复用同一套 —— 但**一只机器人同时只能有一条长连接**，
所以多台路由器同时在线时要给每台建各自的机器人（同一主体下可以建多个）。

## 七、常见问题

| 现象 | 排查 |
|---|---|
| 本地安装报错 | 确认传的是 `*-docker-*.ipkg`；旧的原生包 / patch 包已被固件拒绝 |
| 应用起不来 | 应用中心 → Docker 看容器日志（`docker logs ikuai-wol-*`）；确认 Docker 模块已安装 |
| 配置页打不开 | 确认容器在跑；端口被占用时在应用「设置」改 `APP_PORT_WEB` 后重装 / 重启；老固件下可能要用 `http://172.18.20.1:18080` |
| 状态一直「未订阅」 | Bot ID / Secret 填错（Secret 只显示一次，丢了就重置一个）；或路由器出不了外网 |
| 群里 @ 了没反应 | ① 机器人**可见范围**没包含发消息的人 ② 没把机器人**拉进群** ③ 用的是「群机器人」而不是「智能机器人」（前者收不到消息） |
| 回复成功但电脑没开机 | 第五节逐项查；先用设备行的「测试」按钮单独发包，并在「日志」里看记录 |
| 唤醒报错或爱快登录失败 | 爱快账号密码错（注意大小写和末尾符号）；`ikuai_url` 是否指向正确的管理地址 |
| 小爱说「打开电脑」没反应 | ① 配置页「小爱通道」是否在线 ② 米家里这个设备是否在线 ③ 主题后三位是不是 `001`/`006` ④ 说的名字和米家设备名是否一致 |
| 小爱回「设备离线」 | 插件没连上巴法云：核对私钥 / 主题；确认路由器能出网（9503 / 8344） |
| 日志「订阅主题被拒绝」 | 私钥有效但主题不对：巴法云控制台确认主题存在且名字一致；或主题建成 TCP 类型 → 协议选「自动 / 仅 TCP」 |
| 唤醒后米家开关一直显示「开」 | 插件会在 3 秒后发 `off` 回弹；一直不回弹就看日志有没有「发布失败」 |
| 想限制谁能用 | 配置页填「白名单」（企微 userid，逗号分隔） |
| 配置页怕被同事乱改 | 配置页填「访问令牌」，之后打开页面要输入 |

## 八、开发 / 打包

```bash
cd src
go test ./...            # 34 项单测（含巴法云 MQTT 端到端、热重载不阻塞）
go vet ./...

# 交叉编译静态二进制（爱快系统里没有 glibc，必须 CGO_ENABLED=0）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ../build/linux-amd64/ikuai-wol .
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ../build/linux-arm64/ikuai-wol .

# 打 docker 应用包（无需本机装 Docker：脚本手工构建 OCI + legacy 双格式镜像）
python tools/build_docker.py --arch amd64 --bin ../build/linux-amd64/ikuai-wol
python tools/build_docker.py --arch arm64 --bin ../build/linux-arm64/ikuai-wol
python tools/build_docker.py --verify ../dist/ikuai-wol-1.3.2-docker-x86_64.ipkg
```

- 依赖：Go 1.22+（**零第三方依赖**，WebSocket / MQTT 客户端都是标准库手写）、Python 3.8+
- `tools/_assets/` 放着打镜像要用的 CA 根证书与 `Asia/Shanghai` 时区文件，
  是从官方 alpine 镜像里抽出来固化的，构建时不需要联网
- `--verify` 会逐个校验 blob sha256、`diff_ids`、`RepoTags`、包结构条目数、ELF 架构

## 九、仓库结构

```
.
├── src/                        Go 源码（单 package，约 4.5k 行）
│   ├── main.go                 入口、日志、命令行（--list / --test-mac）
│   ├── bot.go                  企微长连接（握手 + 订阅 + 心跳 + 回包）
│   ├── wsclient.go             WebSocket 客户端（纯标准库）
│   ├── bemfa.go                巴法云 MQTT / TCP 通道
│   ├── command.go              指令解析与回复文案
│   ├── config.go               配置结构、环境变量种子、校验
│   ├── ikuaiwake.go            调爱快网络唤醒接口
│   ├── httpserver.go           内置 Web 配置页 API
│   ├── status.go               运行状态 / 环形日志
│   ├── supervisor.go           长连接热重载（异步换代）
│   └── web/index.html          配置页（go:embed）
├── tools/
│   ├── build_docker.py         docker 应用包打包器（含 --verify）
│   ├── build_native.py         原生市场包打包器（存档用）
│   ├── build.py                iKuaiPatch 风格打包器（存档用）
│   ├── make-logo.py            生成应用图标
│   ├── wol-pc-setup/           Windows 一键开启 WOL 的小工具（Go）
│   └── _assets/                打镜像用的 CA / 时区文件
├── docs/
│   ├── WOL-开机设置-华硕戴尔.md
│   └── 设计与踩坑.md           为什么这么设计、协议与固件限制
├── packaging/
│   ├── native/                 原生市场包骨架（type 0，固件拒绝，存档）
│   └── ikuai-patch-legacy/     iKuaiPatch 风格骨架（已废弃，存档）
├── legacy/python-wecom-wol/    早期 Python 独立容器版（已归档）
└── CHANGELOG.md
```

## 十、安全提示

- 配置里存着**企业微信机器人 Secret** 和**爱快管理员账号密码**，`/data/config.json` 明文保存。
  路由器本身的访问控制是第一道防线；配置页建议设「访问令牌」，且不要把 18080 映射到公网。
- 机器人进哪个群，那个群的人就能开你办公室的电脑 —— 建议只加工作群，必要时配白名单。
- 群里所有人都能看到机器人回复的设备清单（含 MAC）。介意的话：只加可信的群 / 用白名单。
- 本项目与爱快、企业微信、巴法云均无隶属关系；调用的是各家公开接口，固件升级后接口可能变化。

## 验证情况

不是「应该能跑」，是都跑过：

- `go vet ./...` 无告警；`go test ./...` **34 项单测全过**（指令解析、白名单、巴法云协议帧、WOL 包构造）
- 双架构交叉编译通过：`CGO_ENABLED=0 GOOS=linux` 下 amd64 / arm64 均为静态单文件，约 2.3–2.5 MB
- 打出的 ipkg 经过包内自查：16 个条目、3 个 blob 的 sha256 全部匹配、ELF 架构与包名一致、CA 与 tzdata 就位
- 在真机（爱快 V4 + Docker 模块）上完成过安装、群内唤醒、语音唤醒、改端口后热重载

仓库带 CI：推 `main` 会自动跑 `go vet` + 34 项单测 + 双架构编译（见 `.github/workflows/tests.yml`）。

## License

[MIT](LICENSE)。构建产物中随包分发的第三方资源（Mozilla CA 证书、IANA 时区数据、Go 标准库）见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
