package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// 指令关键词（与 Python 版保持一致，已在真机指令解析测试中验证过）
var (
	kWake   = []string{"开机", "唤醒", "启动", "打开", "开启", "wake", "wol", "power on", "poweron", "boot"}
	kStatus = []string{"状态", "在吗", "status", "ping", "在线"}
	kHelp   = []string{"帮助", "help", "菜单", "?", "？"}
	kList   = []string{"列表", "list", "设备"}
)

// 口语前缀，剥离后再匹配设备名（「帮我打开一下办公电脑」也能命中）
var noisePrefix = []string{"帮我", "帮忙", "麻烦", "请", "给我", "把", "一下", "下", "的"}

const (
	cmdHelp   = "help"
	cmdStatus = "status"
	cmdList   = "list"
	cmdWake   = "wake"
	cmdNone   = "none"
)

// Engine 指令引擎：把群消息文本翻译成动作 + 回复文案
type Engine struct {
	cfg       *Config
	startedAt time.Time
	status    *StatusStore

	connMu sync.Mutex
	conns  map[*WSConn]struct{} // 当前活跃的 WebSocket 连接（换代时用于主动关闭）
}

func NewEngine(cfg *Config, st *StatusStore) *Engine {
	return &Engine{cfg: cfg, startedAt: time.Now(), status: st, conns: make(map[*WSConn]struct{})}
}

// registerConn 登记一条活跃连接
func (e *Engine) registerConn(c *WSConn) {
	e.connMu.Lock()
	e.conns[c] = struct{}{}
	e.connMu.Unlock()
}

// unregisterConn 注销一条连接
func (e *Engine) unregisterConn(c *WSConn) {
	e.connMu.Lock()
	delete(e.conns, c)
	e.connMu.Unlock()
}

// closeAll 主动关闭全部活跃连接，让读循环立刻退出（热重载/关闭时不阻塞）
func (e *Engine) closeAll() {
	e.connMu.Lock()
	conns := make([]*WSConn, 0, len(e.conns))
	for c := range e.conns {
		conns = append(conns, c)
	}
	e.connMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// handle 返回应回复给群里的 markdown 文本
func (e *Engine) handle(text string) string {
	t := stripAt(text)
	low := strings.ToLower(t)

	if t == "" {
		return e.help()
	}
	if containsAny(low, kHelp) {
		return e.help()
	}
	if containsAny(low, kList) {
		return e.list()
	}
	if containsAny(low, kStatus) {
		return e.statusText()
	}
	if hit := firstHit(low, kWake); hit != "" {
		arg := cleanArg(strings.Replace(t, hit, "", 1))
		return e.wake(arg)
	}
	return fmt.Sprintf("没听懂 `%s`。\n\n%s", t, e.help())
}

func (e *Engine) help() string {
	var b strings.Builder
	b.WriteString("**可用指令**\n\n`打开 设备名` —— 唤醒指定设备\n`打开` —— 唤醒（只登记了一台时可直接用）\n")
	if len(e.cfg.Targets) > 0 {
		b.WriteString("\n**已登记设备**\n")
		for _, t := range e.cfg.Targets {
			fmt.Fprintf(&b, "- %s —— `%s`\n", t.Name, t.MAC)
		}
		b.WriteString("\n也支持：`开机` / `唤醒` / `启动` 等说法。")
	} else {
		b.WriteString("\n⚠️ 还没登记设备，请在路由器后台的插件页面里添加。")
	}
	b.WriteString("\n\n`状态` —— 查看机器人是否在线\n`帮助` —— 显示本菜单")
	return b.String()
}

func (e *Engine) list() string {
	if len(e.cfg.Targets) == 0 {
		return "⚠️ 还没有登记任何设备，请在路由器后台的插件页面里添加。"
	}
	var b strings.Builder
	b.WriteString("**已登记设备**\n\n")
	for _, t := range e.cfg.Targets {
		fmt.Fprintf(&b, "- %s —— `%s`\n", t.Name, t.MAC)
	}
	return b.String()
}

func (e *Engine) statusText() string {
	up := time.Since(e.startedAt).Round(time.Second)
	return fmt.Sprintf("✅ 在线，随时可以唤醒。\n\n设备数：%d\n机器人连接：%d/%d\n已运行：%s\n时间：%s",
		len(e.cfg.Targets), e.status.ConnectedCount(), len(e.cfg.Bots),
		up, time.Now().Format("2006-01-02 15:04:05"))
}

// wake 执行唤醒并生成回复
func (e *Engine) wake(arg string) string {
	picked := e.cfg.findTarget(arg)

	if len(picked) == 0 {
		if len(e.cfg.Targets) == 0 {
			return "⚠️ 没有登记任何设备，请在路由器后台的插件页面里添加。"
		}
		if arg != "" {
			var names []string
			for _, t := range e.cfg.Targets {
				names = append(names, t.Name)
			}
			return fmt.Sprintf("❓ 没找到设备「%s」。\n\n已登记：%s", arg, strings.Join(names, " / "))
		}
		var b strings.Builder
		b.WriteString("请指定要唤醒哪台设备：\n\n")
		for _, t := range e.cfg.Targets {
			fmt.Fprintf(&b, "- `打开 %s`\n", t.Name)
		}
		return b.String()
	}

	// 模糊匹配到多台时拒绝执行，避免误开别人的电脑
	if len(picked) > 1 && arg != "" {
		var b strings.Builder
		b.WriteString("匹配到多台设备，为安全起见没有全部唤醒：\n\n")
		for _, t := range picked {
			fmt.Fprintf(&b, "- %s\n", t.Name)
		}
		fmt.Fprintf(&b, "\n请写明是哪一台，例如 `打开 %s`", picked[0].Name)
		return b.String()
	}

	var b strings.Builder
	for _, t := range picked {
		if _, err := wakeOne(e.cfg, t); err != nil {
			logf("唤醒失败 -> %s (%s): %v", t.Name, t.MAC, err)
			fmt.Fprintf(&b, "❌ （%s）唤醒失败：%v\n", t.Name, err)
			continue
		}
		logf("爱快API唤醒成功 -> %s (%s)", t.Name, t.MAC)
		e.status.AddWake()
		fmt.Fprintf(&b, "✅ 已向（%s）发出唤醒指令\n`%s`\n请稍后。%s\n", t.Name, t.MAC, e.replyTail())
	}
	return b.String()
}

// replyTail 唤醒成功后的尾语：配置了 ReplyTail 就用它，否则按时间轮换内置趣味文案
func (e *Engine) replyTail() string {
	if tail := strings.TrimSpace(e.cfg.ReplyTail); tail != "" {
		return tail
	}
	facts := []string{
		"欢迎加班，电脑正在慢慢睁眼 👀",
		"能量注入中…欢迎加班 ⚡",
		"已唤醒，起来搬砖啦～",
		"开机魔法已释放，欢迎加班 ✨",
		"电脑伸了个懒腰，准备上班 😄",
		"叮！你的打工搭子已上线 💻",
	}
	return facts[int(time.Now().UnixNano())%len(facts)]
}

// ---------------- 文本处理小工具 ----------------

// stripAt 去掉企微回调里的开头 @提及，如 "@开机助手 打开 办公电脑"
func stripAt(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "@") {
		parts := strings.SplitN(t, " ", 2)
		if len(parts) > 1 {
			return strings.TrimSpace(parts[1])
		}
		return ""
	}
	return t
}

// cleanArg 剥掉「帮我 / 一下 / 请 / 的」这类口语前后缀
func cleanArg(s string) string {
	s = strings.Trim(s, " ：:，,。.!！?？\t")
	for changed := true; changed; {
		changed = false
		for _, w := range noisePrefix {
			if strings.HasPrefix(s, w) && len([]rune(s)) > len([]rune(w)) {
				s = strings.TrimSpace(strings.TrimPrefix(s, w))
				changed = true
				break
			}
		}
	}
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "：: ")
	s = strings.TrimSuffix(s, "的")
	return strings.TrimSpace(s)
}

func containsAny(s string, keys []string) bool {
	for _, k := range keys {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// firstHit 返回第一个命中的关键词（按关键词原样，用于从原句中剔除）
func firstHit(low string, keys []string) string {
	for _, k := range keys {
		if strings.Contains(low, k) {
			return k
		}
	}
	return ""
}
