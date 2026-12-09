package main

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// BotStat 单个机器人的运行状态
type BotStat struct {
	Label      string `json:"label"`
	BotID      string `json:"bot_id"` // 已脱敏，只留前 8 位
	Connected  bool   `json:"connected"`
	Subscribed bool   `json:"subscribed"`
	MsgCount   int64  `json:"msg_count"`
	LastMsgAt  string `json:"last_msg_at"`
	LastError  string `json:"last_error"`
}

// BemfaStat 小爱同学（巴法云）通道状态
type BemfaStat struct {
	Enabled    bool   `json:"enabled"`
	Connected  bool   `json:"connected"`
	Subscribed bool   `json:"subscribed"`
	Server     string `json:"server"`
	Topic      string `json:"topic"`
	Proto      string `json:"proto"` // 当前实际使用的协议：mqtt / tcp
	MsgCount   int64  `json:"msg_count"`
	WakeCount  int64  `json:"wake_count"`
	LastMsg    string `json:"last_msg"`
	LastMsgAt  string `json:"last_msg_at"`
	LastError  string `json:"last_error"`
}

// StatusStore 运行状态汇总，落盘为 JSON 供插件页与 service.sh 读取
type StatusStore struct {
	mu        sync.Mutex
	path      string
	startedAt time.Time
	bots      map[string]*BotStat
	wakeCount int64
	lastError string
	bemfa     BemfaStat
}

func NewStatusStore(path string) *StatusStore {
	return &StatusStore{
		path:      path,
		startedAt: time.Now(),
		bots:      map[string]*BotStat{},
	}
}

func (s *StatusStore) Register(label, botID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.bots[label]; !ok {
		masked := botID
		if len(masked) > 8 {
			masked = masked[:8] + "…"
		}
		s.bots[label] = &BotStat{Label: label, BotID: masked}
	}
	s.flushLocked()
}

// ResetBots 清空机器人状态表（配置热重载时用，避免旧凭证的状态残留）
func (s *StatusStore) ResetBots() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bots = map[string]*BotStat{}
	s.flushLocked()
}

func (s *StatusStore) Update(label string, fn func(b *BotStat)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.bots[label]; ok {
		fn(b)
	}
	s.flushLocked()
}

// AddWake 记一次成功唤醒
func (s *StatusStore) AddWake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wakeCount++
	s.flushLocked()
}

// ---------------------------------------------------------------- 小爱通道状态

// SetBemfaConfig 热重载时重置通道配置与连接状态
func (s *StatusStore) SetBemfaConfig(enabled bool, server, topic string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa = BemfaStat{Enabled: enabled, Server: server, Topic: topic}
	s.flushLocked()
}

func (s *StatusStore) SetBemfaConnected(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.Connected = v
	s.flushLocked()
}

func (s *StatusStore) SetBemfaSubscribed(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.Subscribed = v
	s.flushLocked()
}

// SetBemfaProto 记录当前实际使用的协议（mqtt / tcp）
func (s *StatusStore) SetBemfaProto(proto string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.Proto = proto
	s.flushLocked()
}

func (s *StatusStore) SetBemfaMessage(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.MsgCount++
	s.bemfa.LastMsg = msg
	s.bemfa.LastMsgAt = time.Now().Format("2006-01-02 15:04:05")
	s.bemfa.LastError = ""
	s.flushLocked()
}

func (s *StatusStore) SetBemfaWake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.WakeCount++
	s.flushLocked()
}

func (s *StatusStore) SetBemfaError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bemfa.LastError = msg
	s.flushLocked()
}

func (s *StatusStore) SetError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastError = msg
	s.flushLocked()
}

// ConnectedCount 已订阅成功的机器人数
func (s *StatusStore) ConnectedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.bots {
		if b.Subscribed {
			n++
		}
	}
	return n
}

// snapshot 生成对外暴露的状态 JSON
func (s *StatusStore) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *StatusStore) snapshotLocked() map[string]any {
	bots := make([]BotStat, 0, len(s.bots))
	total, subscribed, connected := 0, 0, 0
	var msgCount int64
	for _, b := range s.bots {
		cp := *b
		bots = append(bots, cp)
		total++
		if b.Subscribed {
			subscribed++
		}
		if b.Connected {
			connected++
		}
		msgCount += b.MsgCount
	}
	return map[string]any{
		"started_at":      s.startedAt.Format("2006-01-02 15:04:05"),
		"uptime_sec":      int64(time.Since(s.startedAt).Seconds()),
		"bots_total":      total,
		"bots_connected":  connected,
		"bots_subscribed": subscribed,
		"msg_count":       msgCount,
		"wake_count":      s.wakeCount,
		"last_error":      s.lastError,
		"bots":            bots,
		"bemfa":           s.bemfa,
	}
}

// flushLocked 原子写入状态文件（调用方需持锁）
func (s *StatusStore) flushLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.snapshotLocked(), "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// Flush 定时兜底刷新（uptime 等字段需要持续更新）
func (s *StatusStore) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushLocked()
}

// SnapshotJSON 供 --status 输出
func (s *StatusStore) SnapshotJSON() string {
	data, err := json.Marshal(s.snapshot())
	if err != nil {
		return "{}"
	}
	return string(data)
}
