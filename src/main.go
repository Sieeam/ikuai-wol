package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const version = "1.3.2"

const (
	// 日志环形缓冲默认容量（行数）；可通过环境变量 WOL_LOG_MAX_LINES 覆盖
	defaultLogMaxLines = 500
	// 落盘日志文件上限（字节），超过则截断保留尾部；防止 run.log 无限增长撑爆存储
	logFileMaxBytes = 1 * 1024 * 1024 // 1MB
)

var (
	logMu   sync.Mutex
	logRing = newRingBuf(logMaxLines())
	// 落盘日志文件的路径（由 start.sh 重定向 stdout 时写入；若为空则只写内存缓冲）
	logFilePath string
)

func logMaxLines() int {
	if v := strings.TrimSpace(os.Getenv("WOL_LOG_MAX_LINES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultLogMaxLines
}

// logf 统一日志格式：输出到 stdout（start.sh 重定向到 log/run.log），同时进环形缓冲供 Web 页查看
func logf(format string, args ...any) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	logMu.Lock()
	fmt.Println(line)
	logMu.Unlock()
	logRing.add(line)
	appendLogFile(line)
}

// appendLogFile 把日志追加到落盘文件，并做大小上限截断（保留尾部最近内容）
func appendLogFile(line string) {
	if logFilePath == "" {
		return
	}
	f, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")

	if info, err := f.Stat(); err == nil && info.Size() > logFileMaxBytes {
		// 超限：读回尾部 logFileMaxBytes/2 内容，重写文件（简单可靠的滚动截断）
		_ = truncateLogFile(f)
	}
}

// truncateLogFile 截断日志文件，只保留尾部约一半上限的内容
func truncateLogFile(f *os.File) error {
	const keep = logFileMaxBytes / 2
	_ = f.Close()
	data, err := os.ReadFile(logFilePath)
	if err != nil {
		return err
	}
	if len(data) <= keep {
		return nil
	}
	// 从中间截断，尽量落在换行边界
	start := len(data) - keep
	if idx := bytes.IndexByte(data[start:], '\n'); idx >= 0 {
		start += idx + 1
	}
	return os.WriteFile(logFilePath, data[start:], 0o644)
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	defaultCfg := envOr("IKUAI_WOL_CONFIG", "config.json")
	defaultStatus := envOr("IKUAI_WOL_STATUS", "status.json")
	defaultListen := ":18080"
	if v := strings.TrimSpace(os.Getenv("APP_PORT_WEB")); v != "" {
		defaultListen = ":" + v
	}

	cfgPath := flag.String("c", defaultCfg, "配置文件路径")
	statusPath := flag.String("s", defaultStatus, "运行状态文件路径")
	wsURL := flag.String("ws", wsDefaultURL, "长连接地址")
	listen := flag.String("listen", defaultListen, "Web 配置页监听地址（如 :18080）")

	showVersion := flag.Bool("version", false, "显示版本号")
	showStatus := flag.Bool("status", false, "输出运行状态 JSON")
	listConf := flag.Bool("list", false, "输出配置摘要 JSON")
	checkConf := flag.Bool("check", false, "仅校验配置，不启动")
	testName := flag.String("test", "", "测试唤醒：按设备名发送魔术包")
	testMAC := flag.String("test-mac", "", "测试唤醒：直接指定 MAC")
	testBcast := flag.String("test-bcast", "", "测试唤醒：指定广播地址")

	flag.Parse()

	if *showVersion {
		fmt.Printf("ikuai-wol %s\n", version)
		return
	}

	// 运行状态查询（不加载配置也能用）
	if *showStatus {
		data, err := os.ReadFile(*statusPath)
		if err != nil {
			fmt.Println(`{"running":false}`)
			return
		}
		fmt.Println(strings.TrimSpace(string(data)))
		return
	}

	// 配置文件优先；不存在时用环境变量（应用市场 option.json → app/.env）构建初始配置
	cfg, err := LoadConfigSeeded(*cfgPath)
	if err != nil {
		logf("❌ 配置加载失败: %v", err)
		if *checkConf {
			printJSON(map[string]any{"ok": false, "error": err.Error()})
		}
		os.Exit(1)
	}

	// 测试发包
	if *testName != "" || *testMAC != "" {
		printJSON(wakeTest(cfg, *testName, *testMAC, *testBcast))
		return
	}

	// 配置摘要
	if *listConf {
		targets := make([]map[string]string, 0, len(cfg.Targets))
		for _, t := range cfg.Targets {
			targets = append(targets, map[string]string{"name": t.Name, "mac": t.MAC, "bcast": t.Bcast})
		}
		bots := make([]map[string]string, 0, len(cfg.Bots))
		for _, b := range cfg.Bots {
			id := b.ID
			if len(id) > 8 {
				id = id[:8] + "…"
			}
			bots = append(bots, map[string]string{"label": b.Label, "bot_id": id})
		}
		printJSON(map[string]any{
			"config_path": *cfgPath,
			"bots":        bots,
			"targets":     targets,
			"bcast":       cfg.Bcast,
			"port":        cfg.Port,
			"debug":       cfg.Debug,
		})
		return
	}

	if *checkConf {
		problems := []string{}
		if len(cfg.Bots) == 0 {
			problems = append(problems, "未配置任何机器人凭证（Bot ID / Secret）")
		}
		if len(cfg.Targets) == 0 {
			problems = append(problems, "未登记任何设备")
		}
		printJSON(map[string]any{
			"ok":       len(problems) == 0,
			"bots":     len(cfg.Bots),
			"targets":  len(cfg.Targets),
			"bcast":    cfg.Bcast,
			"port":     cfg.Port,
			"problems": problems,
		})
		return
	}

	// ---------------------------------------------------------------- 正常启动
	addr := normalizeListen(*listen)
	logf("=" + strings.Repeat("=", 58))
	logf("企微开机助手 ikuai-wol %s 启动", version)
	logf("  配置文件: %s", *cfgPath)
	logf("  长连接  : %s", *wsURL)
	logf("  机器人数: %d", len(cfg.Bots))
	for i, b := range cfg.Bots {
		label := b.Label
		if label == "" {
			label = fmt.Sprintf("bot%d", i+1)
		}
		id := b.ID
		if len(id) > 8 {
			id = id[:8] + "…"
		}
		logf("    %s -> %s", label, id)
	}
	logf("  设备数  : %d", len(cfg.Targets))
	for _, t := range cfg.Targets {
		logf("    - %s -> %s", t.Name, t.MAC)
	}
	if cfg.IkuaiUser != "" {
		logf("  唤醒方式: 爱快自带接口 (%s，账号 %s)", cfg.IkuaiURL, cfg.IkuaiUser)
	} else {
		logf("  唤醒方式: ⚠️ 未配置爱快账号，无法唤醒")
	}
	if allow := cfg.allowList(); len(allow) > 0 {
		logf("  白名单  : %s", strings.Join(allow, ", "))
	} else {
		logf("  白名单  : (不限制)")
	}
	if cfg.bemfaEnabled() {
		target := cfg.BemfaTarget
		if target == "" && len(cfg.Targets) == 1 {
			target = cfg.Targets[0].Name
		}
		if target == "" {
			target = "（未指定，登记多台时必须指定）"
		}
		tls := "明文"
		if cfg.BemfaTLS {
			tls = "TLS"
		}
		logf("  小爱通道: 巴法云 %s:%d/%s 主题 %s -> 唤醒 %s",
			cfg.BemfaServer, cfg.BemfaPort, tls, cfg.BemfaTopic, target)
	} else {
		logf("  小爱通道: 未启用（可在配置页「小爱同学（巴法云）」里开启）")
	}
	logf("=" + strings.Repeat("=", 58))

	if len(cfg.Bots) == 0 {
		if cfg.bemfaEnabled() {
			logf("ℹ️ 未配置企微机器人；小爱通道已启用，可只用小爱语音开机。")
		} else {
			logf("⚠️ 尚未配置机器人凭证 —— 打开 Web 配置页填写 Bot ID / Secret 并保存后会自动连接，无需重启。")
		}
	}
	if len(cfg.Targets) == 0 {
		logf("⚠️ 尚未登记设备 —— 在 Web 配置页「设备表」里添加。")
	}

	st := NewStatusStore(*statusPath)
	sup := NewSupervisor(cfg, st, *wsURL)

	// Web 配置页（即使还没配机器人也要起来，否则用户没法填凭证）
	ui := newUIServer(sup, st, *cfgPath, logRing)
	go func() {
		if err := ui.run(addr); err != nil {
			logf("❌ Web 配置页异常退出: %v", err)
		}
	}()

	// 定时刷新状态文件（uptime 等）
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				st.Flush()
			}
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	logf("收到退出信号，正在关闭连接…")
	close(done)
	sup.Shutdown()
	st.Flush()
}

// wakeTest 测试发包的核心逻辑（CLI -test 与 Web 页「测试」按钮共用），返回可 JSON 序列化的结果
func wakeTest(cfg *Config, name, mac, bcast string) map[string]any {
	type result struct {
		Name  string `json:"name"`
		MAC   string `json:"mac"`
		Error string `json:"error,omitempty"`
	}
	out := map[string]any{
		"ok":      false,
		"results": []result{},
	}
	results := []result{}

	var targets []Target
	if strings.TrimSpace(mac) != "" {
		n, err := normalizeMAC(mac)
		if err != nil {
			results = append(results, result{Name: name, MAC: mac, Error: err.Error()})
			out["results"] = results
			return out
		}
		nm := strings.TrimSpace(name)
		if nm == "" {
			nm = "手动测试"
		}
		targets = []Target{{Name: nm, MAC: n, Bcast: strings.TrimSpace(bcast)}}
	} else {
		targets = cfg.findTarget(name)
		if len(targets) == 0 {
			msg := fmt.Sprintf("没找到设备「%s」", name)
			if len(cfg.Targets) == 0 {
				msg = "还没有登记任何设备"
			}
			results = append(results, result{Name: name, Error: msg})
			out["results"] = results
			return out
		}
	}

	ok := false
	for _, t := range targets {
		_, err := wakeOne(cfg, t)
		r := result{Name: t.Name, MAC: t.MAC}
		if err != nil {
			r.Error = err.Error()
			logf("测试唤醒失败 -> %s (%s): %v", t.Name, t.MAC, err)
		} else {
			ok = true
			logf("测试唤醒成功 -> %s (%s)", t.Name, t.MAC)
		}
		results = append(results, r)
	}
	out["ok"] = ok
	out["results"] = results
	return out
}

func printJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		fmt.Println(`{"ok":false,"error":"序列化失败"}`)
		return
	}
	fmt.Println(string(data))
}
