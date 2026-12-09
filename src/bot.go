package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	wsDefaultURL    = "wss://openws.work.weixin.qq.com"
	heartbeatSec    = 30 // 官方建议 30 秒
	readTimeoutSec  = 90 // 超过这么久没有任何帧 → 判定连接已死
	reconnectMaxSec = 60 // 重连退避上限
	dialTimeoutSec  = 15
	maxReplyBytes   = 1900 // 回复内容保守截断
)

// Bot 一个机器人 = 一条长连接
type Bot struct {
	cred   BotCred
	label  string
	cfg    *Config
	engine *Engine
	status *StatusStore
	wsURL  string

	mu         sync.Mutex
	ws         *WSConn
	subscribed bool // 本次会话是否已订阅成功（用于重连退避复位）
}

func NewBot(cred BotCred, label string, cfg *Config, engine *Engine, st *StatusStore, wsURL string) *Bot {
	return &Bot{cred: cred, label: label, cfg: cfg, engine: engine, status: st, wsURL: wsURL}
}

// ---------------------------------------------------------------- 连接生命周期

// Run 带退避的重连循环，直到 stop 关闭
func (b *Bot) Run(stop <-chan struct{}) {
	backoff := 1
	for {
		select {
		case <-stop:
			return
		default:
		}

		err := b.session()
		if err != nil {
			logf("[%s] 连接结束: %v", b.label, err)
			b.setError(err.Error())
		}

		b.status.Update(b.label, func(s *BotStat) {
			s.Connected = false
			s.Subscribed = false
		})

		// 连上过就重置换退，避免抖动后长时间不重连
		if b.everSubscribed() {
			backoff = 1
		}
		wait := backoff
		logf("[%s] %d 秒后重连…", b.label, wait)

		select {
		case <-stop:
			return
		case <-time.After(time.Duration(wait) * time.Second):
		}

		backoff *= 2
		if backoff > reconnectMaxSec {
			backoff = reconnectMaxSec
		}
	}
}

func (b *Bot) everSubscribed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subscribed
}

// session 建立一次连接并处理消息，直到出错返回
func (b *Bot) session() error {
	logf("[%s] 正在连接 %s …", b.label, b.wsURL)

	conn, err := WSDial(b.wsURL, dialTimeoutSec*time.Second)
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}

	b.mu.Lock()
	b.ws = conn
	b.subscribed = false
	b.mu.Unlock()

	b.engine.registerConn(conn)
	defer func() {
		b.engine.unregisterConn(conn)
		b.mu.Lock()
		b.ws = nil
		b.mu.Unlock()
		_ = conn.Close()
	}()

	logf("[%s] WebSocket 已连接，发送订阅请求…", b.label)
	if err := b.sendRaw(conn, map[string]any{
		"cmd":     "aibot_subscribe",
		"headers": map[string]any{"req_id": newReqID()},
		"body":    map[string]any{"bot_id": b.cred.ID, "secret": b.cred.Secret},
	}); err != nil {
		return fmt.Errorf("发送订阅请求失败: %w", err)
	}

	b.status.Update(b.label, func(s *BotStat) { s.Connected = true })

	// 心跳
	hbStop := make(chan struct{})
	defer close(hbStop)
	go b.heartbeatLoop(conn, hbStop)

	// 读循环
	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeoutSec * time.Second))
		op, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if op == opBinary {
			continue
		}
		b.handleFrame(data)
	}
}

func (b *Bot) heartbeatLoop(conn *WSConn, stop <-chan struct{}) {
	ticker := time.NewTicker(heartbeatSec * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if err := b.sendRaw(conn, map[string]any{
				"cmd":     "ping",
				"headers": map[string]any{"req_id": newReqID()},
			}); err != nil {
				logf("[%s] 心跳发送失败，主动断开重连: %v", b.label, err)
				_ = conn.Close() // 让读循环报错退出，触发重连
				return
			}
		}
	}
}

// ---------------------------------------------------------------- 收发

func (b *Bot) sendRaw(conn *WSConn, frame map[string]any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if b.cfg.Debug {
		logf("[%s] >> %s", b.label, string(data))
	}
	return conn.WriteText(string(data))
}

func (b *Bot) send(frame map[string]any) error {
	b.mu.Lock()
	conn := b.ws
	b.mu.Unlock()
	if conn == nil {
		return fmt.Errorf("连接未建立")
	}
	return b.sendRaw(conn, frame)
}

// respond 回复用户消息。
// 官方协议：cmd=aibot_respond_msg，headers.req_id 必须透传回调里的 req_id，
// body 用 stream 类型（一次性回复 = finish:true）。
func (b *Bot) respond(reqID, content string) error {
	if strings.TrimSpace(reqID) == "" {
		return fmt.Errorf("回调里没有 req_id，无法回复")
	}
	return b.send(map[string]any{
		"cmd":     "aibot_respond_msg",
		"headers": map[string]any{"req_id": reqID},
		"body": map[string]any{
			"msgtype": "stream",
			"stream": map[string]any{
				"id":      newReqID(),
				"finish":  true,
				"content": truncateUTF8(content, maxReplyBytes),
			},
		},
	})
}

// ---------------------------------------------------------------- 消息处理

func (b *Bot) handleFrame(data []byte) {
	if b.cfg.Debug {
		logf("[%s] << %s", b.label, string(data))
	}

	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		logf("[%s] 收到无法解析的帧: %v", b.label, err)
		return
	}

	cmd := str(msg["cmd"])
	switch cmd {
	case "pong":
		return
	case "aibot_msg_callback":
		go b.onMessage(msg)
	case "aibot_event_callback":
		logf("[%s] 收到事件回调（进入会话/卡片点击），当前版本忽略", b.label)
	case "":
		// 无 cmd 的响应：订阅结果或主动推送的 ack
		if code, ok := toInt(msg["errcode"]); ok {
			errmsg := str(msg["errmsg"])
			if code == 0 {
				b.mu.Lock()
				b.subscribed = true
				b.mu.Unlock()
				logf("[%s] ✅ 订阅成功，开始接收消息", b.label)
				b.status.Update(b.label, func(s *BotStat) {
					s.Subscribed = true
					s.LastError = ""
				})
			} else {
				logf("[%s] ❌ 订阅失败 errcode=%v errmsg=%s（检查 Bot ID / Secret）", b.label, code, errmsg)
				b.setError(fmt.Sprintf("订阅失败 errcode=%v %s", code, errmsg))
			}
		}
	default:
		// 其他响应（如回复的 ack），调试模式下已打印
	}
}

func (b *Bot) onMessage(msg map[string]any) {
	headers := asMap(msg["headers"])
	reqID := str(headers["req_id"])
	body := asMap(msg["body"])

	user := str(asMap(body["from"])["userid"])
	mtype := str(body["msgtype"])
	chatType := str(body["chattype"])

	b.status.Update(b.label, func(s *BotStat) {
		s.MsgCount++
		s.LastMsgAt = time.Now().Format("2006-01-02 15:04:05")
	})

	// 白名单
	if allow := b.cfg.allowList(); len(allow) > 0 && !containsStr(allow, user) {
		logf("[%s] 拒绝未授权用户: %s", b.label, user)
		_ = b.respond(reqID, "没有权限。")
		return
	}

	if mtype != "text" {
		logf("[%s] 忽略非文本消息 user=%s type=%s", b.label, user, mtype)
		_ = b.respond(reqID, "目前只认文字指令哦，试试发 `打开 设备名`。")
		return
	}

	text := str(asMap(body["text"])["content"])
	logf("[%s] 收到指令 user=%s chat=%s type=%s content=%q",
		b.label, user, str(body["chatid"]), chatType, text)

	answer := b.engine.handle(text)
	if err := b.respond(reqID, answer); err != nil {
		logf("[%s] 回复失败: %v", b.label, err)
	}
}

func (b *Bot) setError(msg string) {
	b.status.Update(b.label, func(s *BotStat) { s.LastError = msg })
	b.status.SetError(msg)
}

// ---------------------------------------------------------------- 小工具

func newReqID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// truncateUTF8 按字节安全截断，不切断多字节字符
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	for len(cut) > 0 {
		r := []rune(cut)
		if string(r) == cut { // 截断处在字符边界
			break
		}
		cut = cut[:len(cut)-1]
	}
	return cut
}
