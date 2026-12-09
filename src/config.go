package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// BotCred 一个企业微信「智能机器人」凭证 = 一条长连接
type BotCred struct {
	Label  string `json:"label"`  // 备注名，便于分辨是哪个主体
	ID     string `json:"id"`     // Bot ID
	Secret string `json:"secret"` // Secret（只显示一次，务必保存好）
}

// Target 一台可被唤醒的设备
type Target struct {
	Name  string `json:"name"`            // 群里叫的名字，例如 办公电脑
	MAC   string `json:"mac"`             // 有线网卡 MAC
	Bcast string `json:"bcast,omitempty"` // 可选：单独指定广播地址（端口隔离时用）
}

// Config 插件配置，落盘为 <包目录>/app/config.json（由内置 Web 配置页维护）
type Config struct {
	Bots       []BotCred `json:"bots"`
	Targets    []Target  `json:"targets"`
	Bcast      string    `json:"bcast"`       // 默认广播地址
	Port       int       `json:"port"`        // 魔术包端口，默认 9
	AllowUsers string    `json:"allow_users"` // 可选：允许触发的 userid，逗号分隔；空=不限制
	UIToken    string    `json:"ui_token"`    // 可选：Web 配置页访问令牌；空=不鉴权（仅局域网可访问）
	Debug      bool      `json:"debug"`       // 打印完整收发 JSON

	// 爱快自带网络唤醒（docker 容器发出的广播包可能被宿主转发层丢弃，此时走爱快宿主接口）
	IkuaiURL  string `json:"ikuai_url"`  // 可选：爱快管理地址，默认 https://192.168.1.1
	IkuaiUser string `json:"ikuai_user"` // 可选：爱快管理员账号；空=不启用爱快接口唤醒
	IkuaiPass string `json:"ikuai_pass"` // 可选：爱快管理员密码

	// 唤醒成功后的回复尾语；空=用内置趣味文案轮换
	ReplyTail string `json:"reply_tail"`

	// 小爱同学（巴法云）：把电脑伪装成米家插座，小爱语音「打开电脑」→ 这里收到 on → 唤醒
	BemfaEnable bool   `json:"bemfa_enable"`
	BemfaUID    string `json:"bemfa_uid"`    // 巴法云私钥（MQTT clientID）
	BemfaTopic  string `json:"bemfa_topic"`  // 主题，如 diannao001（后三位 001=插座 / 006=开关）
	BemfaTarget string `json:"bemfa_target"` // 收到 on 时唤醒哪台设备；空=只登记一台时自动选
	BemfaServer string `json:"bemfa_server"` // 默认 bemfa.com
	BemfaPort   int    `json:"bemfa_port"`   // 默认 9503(TLS) / 9501(明文)
	BemfaTLS    bool   `json:"bemfa_tls"`
	BemfaProto  string `json:"bemfa_proto"` // auto（默认）/ mqtt / tcp
}

// bemfaEnabled 是否具备启动小爱通道的最小配置
func (c *Config) bemfaEnabled() bool {
	return c.BemfaEnable &&
		strings.TrimSpace(c.BemfaUID) != "" &&
		strings.TrimSpace(c.BemfaTopic) != ""
}

// 默认值
const (
	defaultBcast = "192.168.1.255"
	defaultPort  = 9
)

// LoadConfig 读取并规范化配置；文件不存在时返回一份带默认值的空配置
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{Bcast: defaultBcast, Port: defaultPort}, nil
		}
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}

	cfg := &Config{Bcast: defaultBcast, Port: defaultPort}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("配置不是合法 JSON: %w", err)
		}
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadConfigSeeded 配置文件存在走文件；不存在时用环境变量构建初始配置
// （爱快原生包场景：应用市场把 option.json 的值写进 app/.env，start.sh 导出后由这里接收，
//
//	用户之后在 Web 配置页保存后，config.json 成为唯一事实来源）
func LoadConfigSeeded(path string) (*Config, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			cfg := SeedFromEnv()
			if err := cfg.normalize(); err != nil {
				return nil, err
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	return LoadConfig(path)
}

// SeedFromEnv 从环境变量构建配置：
//
//	WC_BOTS      机器人凭证，多条用 ; 或换行分隔，每条 `备注|BotID|Secret`（备注可省：`BotID|Secret`）
//	WC_BOT_ID / WC_BOT_SECRET  单机器人简写（兼容旧变量名）
//	WOL_TARGETS  设备表，多台用 , 或换行分隔，每台 `名称=MAC[@广播地址]`
//	WOL_BCAST / WOL_PORT       默认广播地址 / 端口
//	ALLOW_USERS  白名单 userid，逗号分隔
//	WOL_UI_TOKEN Web 配置页访问令牌
//	DEBUG=1      调试模式
func SeedFromEnv() *Config {
	cfg := &Config{Bcast: defaultBcast, Port: defaultPort}
	if v := strings.TrimSpace(os.Getenv("WOL_BCAST")); v != "" {
		cfg.Bcast = v
	}
	if v := strings.TrimSpace(os.Getenv("WOL_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
			cfg.Port = n
		}
	}
	cfg.Bots = parseBotsEnv(os.Getenv("WC_BOTS"))
	if len(cfg.Bots) == 0 {
		id, sec := strings.TrimSpace(os.Getenv("WC_BOT_ID")), strings.TrimSpace(os.Getenv("WC_BOT_SECRET"))
		if id != "" && sec != "" {
			cfg.Bots = []BotCred{{Label: "bot1", ID: id, Secret: sec}}
		}
	}
	cfg.Targets = parseTargetsEnv(os.Getenv("WOL_TARGETS"))
	cfg.AllowUsers = strings.TrimSpace(os.Getenv("ALLOW_USERS"))
	cfg.UIToken = strings.TrimSpace(os.Getenv("WOL_UI_TOKEN"))
	cfg.Debug = os.Getenv("DEBUG") == "1"
	cfg.IkuaiURL = strings.TrimSpace(os.Getenv("WOL_IKUAI_URL"))
	cfg.IkuaiUser = strings.TrimSpace(os.Getenv("WOL_IKUAI_USER"))
	cfg.IkuaiPass = strings.TrimSpace(os.Getenv("WOL_IKUAI_PASS"))
	cfg.ReplyTail = strings.TrimSpace(os.Getenv("WOL_REPLY_TAIL"))
	cfg.BemfaEnable = strings.TrimSpace(os.Getenv("WOL_BEMFA_ENABLE")) == "1"
	cfg.BemfaUID = strings.TrimSpace(os.Getenv("WOL_BEMFA_UID"))
	cfg.BemfaTopic = strings.TrimSpace(os.Getenv("WOL_BEMFA_TOPIC"))
	cfg.BemfaTarget = strings.TrimSpace(os.Getenv("WOL_BEMFA_TARGET"))
	cfg.BemfaServer = strings.TrimSpace(os.Getenv("WOL_BEMFA_SERVER"))
	cfg.BemfaTLS = strings.TrimSpace(os.Getenv("WOL_BEMFA_TLS")) != "0"
	cfg.BemfaProto = strings.TrimSpace(os.Getenv("WOL_BEMFA_PROTO"))
	if v := strings.TrimSpace(os.Getenv("WOL_BEMFA_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
			cfg.BemfaPort = n
		}
	}
	return cfg
}

func parseBotsEnv(raw string) []BotCred {
	var bots []BotCred
	for _, rec := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == '\n' || r == '\r' }) {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		parts := strings.Split(rec, "|")
		var b BotCred
		switch len(parts) {
		case 2:
			b.ID, b.Secret = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		case 3:
			b.Label, b.ID, b.Secret = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		default:
			logf("⚠️ 跳过格式不对的机器人配置片段（应为 备注|BotID|Secret）: %.24s…", rec)
			continue
		}
		if b.ID == "" || b.Secret == "" {
			continue
		}
		bots = append(bots, b)
	}
	return bots
}

func parseTargetsEnv(raw string) []Target {
	var targets []Target
	for _, rec := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		eq := strings.Index(rec, "=")
		if eq <= 0 {
			logf("⚠️ 跳过格式不对的设备片段（应为 名称=MAC）: %.24s…", rec)
			continue
		}
		name := strings.TrimSpace(rec[:eq])
		rest := strings.TrimSpace(rec[eq+1:])
		mac, bcast := rest, ""
		if at := strings.LastIndex(rest, "@"); at > 0 {
			mac, bcast = strings.TrimSpace(rest[:at]), strings.TrimSpace(rest[at+1:])
		}
		if name == "" || mac == "" {
			continue
		}
		targets = append(targets, Target{Name: name, MAC: mac, Bcast: bcast})
	}
	return targets
}

// normalize 补默认值、清洗空项、规范化 MAC；配置本身有问题时返回 error
func (c *Config) normalize() error {
	if strings.TrimSpace(c.Bcast) == "" {
		c.Bcast = defaultBcast
	}
	if c.Port <= 0 || c.Port > 65535 {
		c.Port = defaultPort
	}
	c.Bcast = strings.TrimSpace(c.Bcast)
	c.AllowUsers = strings.TrimSpace(c.AllowUsers)
	c.UIToken = strings.TrimSpace(c.UIToken)
	c.IkuaiURL = ikuaiTrimURL(c.IkuaiURL)
	c.IkuaiUser = strings.TrimSpace(c.IkuaiUser)
	c.IkuaiPass = strings.TrimSpace(c.IkuaiPass)
	c.ReplyTail = strings.TrimSpace(c.ReplyTail)
	if c.IkuaiUser == "" { // 没填账号时整组字段归零，避免半启用状态
		c.IkuaiPass = ""
	}

	// 小爱通道（巴法云）
	c.BemfaUID = strings.TrimSpace(c.BemfaUID)
	c.BemfaTopic = strings.TrimSpace(c.BemfaTopic)
	c.BemfaTarget = strings.TrimSpace(c.BemfaTarget)
	c.BemfaServer = strings.TrimSpace(c.BemfaServer)
	if c.BemfaServer == "" {
		c.BemfaServer = bemfaDefaultServer
	}
	switch strings.ToLower(strings.TrimSpace(c.BemfaProto)) {
	case "mqtt", "tcp", "auto":
		c.BemfaProto = strings.ToLower(strings.TrimSpace(c.BemfaProto))
	default:
		c.BemfaProto = "auto"
	}
	if c.BemfaProto == "tcp" {
		// TCP 协议固定 8344、明文
		if c.BemfaPort <= 0 || c.BemfaPort == bemfaTLSPort || c.BemfaPort == bemfaPlainPort {
			c.BemfaPort = bemfaTCPPort
		}
		c.BemfaTLS = false
	} else if c.BemfaPort <= 0 || c.BemfaPort > 65535 {
		// 未显式指定端口时默认走 TLS
		c.BemfaPort = bemfaTLSPort
		c.BemfaTLS = true
	}
	if c.BemfaUID == "" || c.BemfaTopic == "" {
		c.BemfaEnable = false
	}

	clean := make([]Target, 0, len(c.Targets))
	for _, t := range c.Targets {
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" || strings.TrimSpace(t.MAC) == "" {
			continue
		}
		mac, err := normalizeMAC(t.MAC)
		if err != nil {
			return fmt.Errorf("设备「%s」的 MAC 有问题: %w", t.Name, err)
		}
		t.MAC = mac
		t.Bcast = strings.TrimSpace(t.Bcast)
		clean = append(clean, t)
	}
	c.Targets = clean

	bots := make([]BotCred, 0, len(c.Bots))
	for i, b := range c.Bots {
		b.ID = strings.TrimSpace(b.ID)
		b.Secret = strings.TrimSpace(b.Secret)
		if b.ID == "" || b.Secret == "" {
			continue
		}
		if strings.TrimSpace(b.Label) == "" {
			b.Label = fmt.Sprintf("bot%d", i+1)
		}
		bots = append(bots, b)
	}
	c.Bots = bots
	return nil
}

// SaveConfig 原子写入配置（先写临时文件再改名，避免断电写坏）
func SaveConfig(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// findTarget 精确匹配优先，其次模糊包含匹配（可能返回多台）
func (c *Config) findTarget(arg string) []Target {
	arg = strings.TrimSpace(arg)
	if arg != "" {
		for _, t := range c.Targets {
			if t.Name == arg {
				return []Target{t}
			}
		}
		var hit []Target
		for _, t := range c.Targets {
			if strings.Contains(t.Name, arg) || strings.Contains(arg, t.Name) {
				hit = append(hit, t)
			}
		}
		return hit
	}
	if len(c.Targets) == 1 { // 只登记一台时可直接「打开」
		return []Target{c.Targets[0]}
	}
	return nil
}

// allowList 解析白名单
func (c *Config) allowList() []string {
	if c.AllowUsers == "" {
		return nil
	}
	var out []string
	for _, u := range strings.Split(c.AllowUsers, ",") {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}
