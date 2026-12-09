package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

// ---------------------------------------------------------------- 日志环形缓冲

// ringBuf 保存最近 N 行日志，供 Web 配置页实时查看（stdout 仍照常输出）
type ringBuf struct {
	mu    sync.Mutex
	lines []string
	cap   int
}

func newRingBuf(cap int) *ringBuf { return &ringBuf{cap: cap, lines: make([]string, 0, cap)} }

func (r *ringBuf) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) >= r.cap {
		r.lines = r.lines[1:]
	}
	r.lines = append(r.lines, s)
}

func (r *ringBuf) get() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.lines))
	copy(out, r.lines)
	return out
}

// clear 清空内存日志缓冲
func (r *ringBuf) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = r.lines[:0]
}

// ---------------------------------------------------------------- 长连接 supervisor

// Supervisor 管理全部机器人长连接，支持配置热重载：
// 停掉旧一代连接 → 换新配置 → 起新一代（Web 页保存配置时调用 Apply）
type Supervisor struct {
	mu     sync.Mutex
	cfg    *Config
	engine *Engine
	gen    *botGen
	st     *StatusStore
	wsURL  string
	bemfa  *bemfaWorker
}

func NewSupervisor(cfg *Config, st *StatusStore, wsURL string) *Supervisor {
	s := &Supervisor{st: st, wsURL: wsURL}
	s.Apply(cfg)
	return s
}

// generation 标识一代连接；Apply 换代时旧代 goroutine 会随自己 stop 退出，
// 新代 goroutine 不等待旧代退出（否则热重载会被 90s 读超时/60s 退避卡死）。
type botGen struct {
	stop chan struct{}
	wg   sync.WaitGroup
}

// Apply 应用新配置并重建全部长连接（异步换代，立即返回，不阻塞保存请求）
func (s *Supervisor) Apply(cfg *Config) {
	s.mu.Lock()
	old := s.gen
	oldEngine := s.engine
	// 关闭旧代连接：先关 stopCh，旧代 goroutine 会随自己 stop 退出
	if old != nil {
		close(old.stop)
	}

	s.cfg = cfg
	s.engine = NewEngine(cfg, s.st)
	s.st.ResetBots()

	gen := &botGen{stop: make(chan struct{})}
	s.gen = gen
	s.mu.Unlock()

	// 主动断开旧代活跃连接（锁外执行，避免写超时阻塞持有 supervisor 锁）
	if oldEngine != nil {
		oldEngine.closeAll()
	}

	for i, cred := range cfg.Bots {
		label := cred.Label
		if label == "" {
			label = fmt.Sprintf("bot%d", i+1)
		}
		s.st.Register(label, cred.ID)
		gen.wg.Add(1)
		go func(c BotCred, l string) {
			defer gen.wg.Done()
			NewBot(c, l, cfg, s.engine, s.st, s.wsURL).Run(gen.stop)
		}(cred, label)
	}

	// 小爱同学（巴法云）通道
	s.st.SetBemfaConfig(cfg.bemfaEnabled(), cfg.BemfaServer, cfg.BemfaTopic)
	s.mu.Lock()
	s.bemfa = nil
	s.mu.Unlock()
	if cfg.bemfaEnabled() {
		w := newBemfaWorker(cfg, s.st)
		s.mu.Lock()
		s.bemfa = w
		s.mu.Unlock()
		gen.wg.Add(1)
		go func() {
			defer gen.wg.Done()
			w.Run(gen.stop)
		}()
	}

	// 旧代 goroutine 在后台自行退出，不阻塞返回
	if old != nil {
		go old.wg.Wait()
	}
}

func (s *Supervisor) Current() *Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Shutdown 停掉全部连接并等待退出
func (s *Supervisor) Shutdown() {
	s.mu.Lock()
	gen := s.gen
	eng := s.engine
	s.gen = nil
	s.mu.Unlock()
	if gen != nil {
		close(gen.stop)
		if eng != nil {
			eng.closeAll()
		}
		gen.wg.Wait()
	}
}

// ---------------------------------------------------------------- Web 配置页服务

type uiServer struct {
	sup     *Supervisor
	st      *StatusStore
	cfgPath string
	ring    *ringBuf
	started time.Time
}

func newUIServer(sup *Supervisor, st *StatusStore, cfgPath string, ring *ringBuf) *uiServer {
	return &uiServer{sup: sup, st: st, cfgPath: cfgPath, ring: ring, started: time.Now()}
}

// normalizeListen 接受 "18080" / ":18080" / "0.0.0.0:18080" 三种写法
func normalizeListen(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ":18080"
	}
	if !strings.Contains(addr, ":") {
		return ":" + addr
	}
	return addr
}

func (u *uiServer) run(addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", u.handleIndex)
	mux.HandleFunc("/api/config", u.withAuth(u.handleConfig))
	mux.HandleFunc("/api/status", u.withAuth(u.handleStatus))
	mux.HandleFunc("/api/test", u.withAuth(u.handleTest))
	mux.HandleFunc("/api/logs", u.withAuth(u.handleLogs))
	mux.HandleFunc("/api/logs/clear", u.withAuth(u.handleLogsClear))

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", addr, err)
	}
	logf("Web 配置页已就绪: http://<路由器IP>%s", addr)
	return http.Serve(ln, mux)
}

// withAuth 配置了 ui_token 时要求 X-WOL-Token 头或 ?token= 参数匹配
func (u *uiServer) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := u.sup.Current().UIToken
		if tok != "" && r.Header.Get("X-WOL-Token") != tok && r.URL.Query().Get("token") != tok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "需要访问令牌"})
			return
		}
		next(w, r)
	}
}

func (u *uiServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

// handleConfig GET 返回当前配置；POST 校验 → 落盘 → 热重载长连接
func (u *uiServer) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": u.sup.Current()})
	case http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
			return
		}
		cfg := &Config{}
		if err := json.Unmarshal(body, cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "不是合法 JSON: " + err.Error()})
			return
		}
		if err := cfg.normalize(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := SaveConfig(u.cfgPath, cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "配置落盘失败: " + err.Error()})
			return
		}
		u.sup.Apply(cfg)
		logf("配置已更新并热重载：机器人 %d 个，设备 %d 台", len(cfg.Bots), len(cfg.Targets))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "bots": len(cfg.Bots), "targets": len(cfg.Targets),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "方法不支持"})
	}
}

func (u *uiServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := u.sup.Current()
	snap := u.st.snapshot()
	snap["ok"] = true
	snap["version"] = version
	snap["targets_total"] = len(cfg.Targets)
	snap["bcast"] = cfg.Bcast
	snap["port"] = cfg.Port
	snap["ui_token_set"] = cfg.UIToken != ""
	writeJSON(w, http.StatusOK, snap)
}

// handleTest POST {name} 或 {mac, bcast?} —— 手动测试发魔术包
func (u *uiServer) handleTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "方法不支持"})
		return
	}
	var req struct {
		Name  string `json:"name"`
		MAC   string `json:"mac"`
		Bcast string `json:"bcast"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "不是合法 JSON"})
		return
	}
	writeJSON(w, http.StatusOK, wakeTest(u.sup.Current(), req.Name, req.MAC, req.Bcast))
}

func (u *uiServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	lines := u.ring.get()
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="ikuai-wol-run.log"`)
		_, _ = w.Write([]byte(strings.Join(lines, "\n")))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": lines, "total": len(lines), "max": u.ring.cap})
}

// handleLogsClear 清空内存日志缓冲 + 落盘日志文件
func (u *uiServer) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "方法不支持"})
		return
	}
	u.ring.clear()
	// 同步清空落盘日志文件（若启用了）
	if logFilePath != "" {
		logMu.Lock()
		_ = os.WriteFile(logFilePath, nil, 0o644)
		logMu.Unlock()
	}
	logf("日志已清空")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	data, err := json.Marshal(v)
	if err != nil {
		_, _ = w.Write([]byte(`{"ok":false,"error":"序列化失败"}`))
		return
	}
	_, _ = w.Write(data)
}
