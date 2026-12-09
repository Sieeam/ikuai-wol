# 第三方组件声明

本项目自有代码以 MIT 许可发布（见 [LICENSE](LICENSE)）。构建产物中随包分发了下列第三方资源，它们不属于本项目原创代码。

## 1. Go 标准库

- 来源：https://go.dev
- 许可：BSD 3-Clause
- 用途：程序本体编译时静态链接，`CGO_ENABLED=0` 单文件二进制，运行时不依赖系统 glibc。
- 产物中形态：编译进 `ikuai-wol` 可执行文件（约 2.3–2.5 MB，已 `-s -w` 裁剪符号）。

## 2. Mozilla CA 证书包

- 文件：`tools/_assets/ca-certificates.crt`（约 213 KB）
- 来源：https://curl.se/ca/cacert.pem ，即 Mozilla 根证书库的公开导出
- 许可：MPL 2.0
- 用途：容器内没有系统 CA 库，程序调用爱快管理接口（HTTPS 自签证书）与企业微信 API（HTTPS 公网证书）时需要一份根证书来校验对端。
- 产物中形态：打进容器镜像的 `/etc/ssl/certs/ca-certificates.crt`。爱快自签证书走单独的「跳过校验」开关，不复用这份 CA。

## 3. IANA 时区数据（tzdata）

- 文件：`tools/_assets/Shanghai`（561 字节，编译后的 TZif 文件）
- 来源：https://www.iana.org/time-zones
- 许可：公有领域（IANA tz database 的公共域声明）
- 用途：容器内没有 `/usr/share/zoneinfo`，而定时巡检、日志时间戳与「几点后自动关机」类逻辑需要正确的本地时间（Asia/Shanghai）。
- 产物中形态：打进镜像的 `/usr/share/zoneinfo/Asia/Shanghai`，`TZ=Asia/Shanghai`。

## 4. 协议实现说明

企业微信智能机器人（WebSocket 长连接）、巴法云 MQTT、WOL 魔术包三套协议**均为标准库手写实现**，没有引入任何第三方 Go 模块：

```
src/go.mod 只有 module 与 go 版本两行，无 require 段
```

因此除上述资源文件外，产物中不含其他第三方代码。

## 5. 商标

爱快（iKuai）、企业微信（WeCom）、小米 / 米家 / 小爱同学、巴法云均为各自权利人的商标。本项目为个人作品，与上述公司无隶属、合作或背书关系，仅调用其公开接口。
