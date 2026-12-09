package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testConfig() *Config {
	return &Config{
		Bots: []BotCred{
			{Label: "主体A", ID: "bot_aaa", Secret: "sec_aaa"},
			{Label: "主体B", ID: "bot_bbb", Secret: "sec_bbb"},
		},
		Targets: []Target{
			{Name: "办公电脑", MAC: "aa:bb:cc:dd:ee:ff"},
			{Name: "戴尔主机", MAC: "11:22:33:44:55:66"},
			{Name: "华硕台式", MAC: "aa:bb:cc:dd:ee:11", Bcast: "192.168.1.255"},
		},
		Bcast: "192.168.1.255",
		Port:  9,
	}
}

// ---- MAC 规范化 ----

func TestNormalizeMAC(t *testing.T) {
	cases := map[string]string{
		"aa:bb:cc:dd:ee:ff":  "aa:bb:cc:dd:ee:ff",
		"AA-BB-CC-DD-EE-FF":  "aa:bb:cc:dd:ee:ff",
		"aabbccddeeff":       "aa:bb:cc:dd:ee:ff",
		"aabb.ccdd.eeff":     "aa:bb:cc:dd:ee:ff",
		" AA BB CC DD EE FF": "aa:bb:cc:dd:ee:ff",
	}
	for in, want := range cases {
		got, err := normalizeMAC(in)
		if err != nil {
			t.Fatalf("normalizeMAC(%q) 报错: %v", in, err)
		}
		if got != want {
			t.Errorf("normalizeMAC(%q) = %q, want %q", in, got, want)
		}
	}

	for _, bad := range []string{"", "abc", "zz:zz:zz:zz:zz:zz", "aa:bb:cc:dd:ee:ff:00"} {
		if _, err := normalizeMAC(bad); err == nil {
			t.Errorf("normalizeMAC(%q) 应当报错但通过了", bad)
		}
	}
}

// ---- 设备匹配 ----

func TestFindTarget(t *testing.T) {
	cfg := testConfig()

	if got := cfg.findTarget("办公电脑"); len(got) != 1 || got[0].Name != "办公电脑" {
		t.Errorf("精确匹配失败: %+v", got)
	}
	if got := cfg.findTarget("戴尔"); len(got) != 1 || got[0].Name != "戴尔主机" {
		t.Errorf("模糊匹配失败: %+v", got)
	}
	if got := cfg.findTarget("电脑"); len(got) != 1 || got[0].Name != "办公电脑" {
		t.Errorf("「电脑」应只命中 办公电脑: %+v", got)
	}
	if got := cfg.findTarget("笔记本"); len(got) != 0 {
		t.Errorf("不存在的设备应返回空: %+v", got)
	}
	if got := cfg.findTarget(""); len(got) != 0 {
		t.Errorf("多台设备时空参数应返回空（要求指明）: %+v", got)
	}

	// 只有一台设备时，空参数可直接命中
	single := &Config{Targets: []Target{{Name: "唯一机", MAC: "aa:bb:cc:dd:ee:01"}}}
	if got := single.findTarget(""); len(got) != 1 {
		t.Errorf("单台设备时空参数应命中该台: %+v", got)
	}
}

func TestFindTargetAmbiguous(t *testing.T) {
	cfg := &Config{Targets: []Target{
		{Name: "戴尔电脑", MAC: "aa:bb:cc:dd:ee:01"},
		{Name: "戴尔主机", MAC: "aa:bb:cc:dd:ee:02"},
	}}
	got := cfg.findTarget("戴尔")
	if len(got) != 2 {
		t.Fatalf("应匹配到 2 台，实际 %d", len(got))
	}
}

// ---- 指令引擎 ----

func newTestEngine() *Engine {
	return NewEngine(testConfig(), NewStatusStore(""))
}

func TestEngineCommands(t *testing.T) {
	e := newTestEngine()

	cases := []struct {
		in       string
		mustHave string
		mustNot  string
	}{
		// 用户给的原始例子（唤醒结果取决于是否配置爱快账号，此处只验证「命中了设备并进入唤醒流程」）
		{"@开机助手 打开办公电脑", "办公电脑", "没找到设备"},
		{"@开机助手 帮我打开一下戴尔主机", "戴尔主机", "没找到设备"},
		{"@开机助手 开机 办公电脑", "办公电脑", "没找到设备"},
		{"@开机助手 打开华硕台式", "华硕台式", "没找到设备"},
		{"@开机助手 帮助", "可用指令", "已向"},
		{"@开机助手 状态", "在线", "已向"},
		{"@开机助手 列表", "已登记设备", "已向"},
		{"@开机助手 今天天气怎么样", "没听懂", "已向"},
		// 未知设备：不应进入唤醒流程
		{"@开机助手 打开服务器", "没找到设备", "已向"},
		// 空指令 → 帮助
		{"@开机助手", "可用指令", "已向"},
	}
	for _, c := range cases {
		got := e.handle(c.in)
		if c.mustHave != "" && !strings.Contains(got, c.mustHave) {
			t.Errorf("输入 %q\n  期望包含 %q\n  实际: %s", c.in, c.mustHave, got)
		}
		if c.mustNot != "" && strings.Contains(got, c.mustNot) {
			t.Errorf("输入 %q\n  不应包含 %q\n  实际: %s", c.in, c.mustNot, got)
		}
	}
}

func TestEngineAmbiguousRefuses(t *testing.T) {
	cfg := &Config{
		Targets: []Target{
			{Name: "戴尔电脑", MAC: "aa:bb:cc:dd:ee:01"},
			{Name: "戴尔主机", MAC: "aa:bb:cc:dd:ee:02"},
		},
		Bcast: "192.168.1.255", Port: 9,
	}
	e := NewEngine(cfg, NewStatusStore(""))
	got := e.handle("@开机助手 打开戴尔")
	if !strings.Contains(got, "匹配到多台设备") {
		t.Errorf("多台重名时应拒绝执行，实际: %s", got)
	}
}

func TestEngineNoTargets(t *testing.T) {
	e := NewEngine(&Config{Bcast: "192.168.1.255", Port: 9}, NewStatusStore(""))
	for _, in := range []string{"@开机助手 打开电脑", "@开机助手 列表", "@开机助手 帮助"} {
		got := e.handle(in)
		if strings.Contains(got, "已向") {
			t.Errorf("无设备时不应发包: %s", got)
		}
	}
}

// ---- 文本处理 ----

func TestStripAt(t *testing.T) {
	cases := map[string]string{
		"@开机助手 打开 办公电脑": "打开 办公电脑",
		"打开 办公电脑":       "打开 办公电脑",
		"@开机助手":         "",
		"  @bot  状态  ":  "状态",
	}
	for in, want := range cases {
		if got := stripAt(in); got != want {
			t.Errorf("stripAt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanArg(t *testing.T) {
	cases := map[string]string{
		"办公电脑":   "办公电脑",
		"帮我办公电脑": "办公电脑",
		"一下办公电脑": "办公电脑",
		"的办公电脑":  "办公电脑",
		"办公电脑的":  "办公电脑",
		"「办公电脑」": "「办公电脑」", // 引号不在剥离列表里，保持原样
		"：办公电脑，": "办公电脑",
	}
	for in, want := range cases {
		if got := cleanArg(in); got != want {
			t.Errorf("cleanArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTruncateUTF8(t *testing.T) {
	s := strings.Repeat("中", 1000) // 3000 字节
	got := truncateUTF8(s, 100)
	if len(got) > 100 {
		t.Errorf("截断后长度 %d 超过上限", len(got))
	}
	if !strings.HasPrefix(s, got) {
		t.Errorf("截断结果不是原文前缀")
	}
	if len(got)%3 != 0 {
		t.Errorf("截断切断了多字节字符：长度 %d", len(got))
	}
	if truncateUTF8("abc", 100) != "abc" {
		t.Errorf("短字符串不应被改动")
	}
}

// ---- 配置读写 ----

func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	in := testConfig()
	in.AllowUsers = "zhangsan, lisi"
	in.Debug = true
	if err := SaveConfig(path, in); err != nil {
		t.Fatal(err)
	}

	out, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Bots) != 2 || len(out.Targets) != 3 {
		t.Fatalf("往返后数量不对: bots=%d targets=%d", len(out.Bots), len(out.Targets))
	}
	if out.Targets[2].Bcast != "192.168.1.255" {
		t.Errorf("设备级广播地址丢失: %+v", out.Targets[2])
	}
	if allow := out.allowList(); len(allow) != 2 || allow[0] != "zhangsan" {
		t.Errorf("白名单解析不对: %+v", allow)
	}
	if !out.Debug {
		t.Errorf("debug 标志丢失")
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "not-exist.json"))
	if err != nil {
		t.Fatalf("文件不存在不应报错（首次安装场景）: %v", err)
	}
	if cfg.Bcast != defaultBcast || cfg.Port != defaultPort {
		t.Errorf("应返回默认值: %+v", cfg)
	}
}

func TestLoadConfigBadMAC(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{"bots":[{"id":"a","secret":"b"}],"targets":[{"name":"坏设备","mac":"xx:yy:zz"}],"bcast":"192.168.1.255","port":9}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Errorf("非法 MAC 应导致加载失败（避免静默忽略设备）")
	}
}

func TestLoadConfigNormalizesAndSkipsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
	  "bots":[{"id":"","secret":""},{"id":"okid","secret":"oksec"}],
	  "targets":[{"name":"A","mac":"AA-BB-CC-DD-EE-FF"},{"name":"","mac":"aa:bb:cc:dd:ee:ff"},{"name":"B","mac":""}],
	  "bcast":"", "port":0
	}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "okid" {
		t.Errorf("空凭证应被剔除: %+v", cfg.Bots)
	}
	if len(cfg.Targets) != 1 || cfg.Targets[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("空设备应被剔除且 MAC 需规范化: %+v", cfg.Targets)
	}
	if cfg.Bcast != defaultBcast || cfg.Port != defaultPort {
		t.Errorf("空广播/非法端口应回退默认值: %+v", cfg)
	}
}

// ---- 状态存储 ----

func TestStatusStoreFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	st := NewStatusStore(path)
	st.Register("主体A", "bot_abcdefghijkl")
	st.Update("主体A", func(b *BotStat) { b.Connected = true; b.Subscribed = true })
	st.AddWake()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("状态文件不是合法 JSON: %v", err)
	}
	if m["bots_subscribed"].(float64) != 1 {
		t.Errorf("bots_subscribed 应为 1: %v", m["bots_subscribed"])
	}
	if m["wake_count"].(float64) != 1 {
		t.Errorf("wake_count 应为 1: %v", m["wake_count"])
	}
	if st.ConnectedCount() != 1 {
		t.Errorf("ConnectedCount 应为 1")
	}
	// bot_id 必须脱敏
	bots := m["bots"].([]any)
	if masked := bots[0].(map[string]any)["bot_id"].(string); !strings.Contains(masked, "…") {
		t.Errorf("bot_id 应脱敏: %v", masked)
	}
}

// ---------------- 1.1.0 新增：环境变量种子 / Web API / 热重载 ----------------

func TestSeedFromEnv(t *testing.T) {
	t.Setenv("WC_BOTS", "总部|bot_aaa|sec_aaa;bot_bbb|sec_bbb\n分公司|bot_ccc|sec_ccc")
	t.Setenv("WOL_TARGETS", "办公电脑=AA-BB-CC-DD-EE-FF,戴尔主机=11:22:33:44:55:66@192.168.1.255\n华硕=aabbccddee11")
	t.Setenv("WOL_BCAST", "10.0.0.255")
	t.Setenv("WOL_PORT", "7")
	t.Setenv("ALLOW_USERS", " zq , tom ")
	t.Setenv("WOL_UI_TOKEN", "tok123")

	cfg := SeedFromEnv()
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if len(cfg.Bots) != 3 {
		t.Fatalf("机器人应为 3 个: %d", len(cfg.Bots))
	}
	if cfg.Bots[0].Label != "总部" || cfg.Bots[0].ID != "bot_aaa" || cfg.Bots[0].Secret != "sec_aaa" {
		t.Errorf("第一条机器人解析错: %+v", cfg.Bots[0])
	}
	if cfg.Bots[1].Label != "" && cfg.Bots[1].Label != "bot2" {
		// 无备注的应在 normalize 时补 label
		t.Errorf("无备注机器人 label: %q", cfg.Bots[1].Label)
	}
	if len(cfg.Targets) != 3 {
		t.Fatalf("设备应为 3 台: %d", len(cfg.Targets))
	}
	if cfg.Targets[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("MAC 应规范化: %s", cfg.Targets[0].MAC)
	}
	if cfg.Targets[1].Bcast != "192.168.1.255" {
		t.Errorf("设备级广播地址: %s", cfg.Targets[1].Bcast)
	}
	if cfg.Bcast != "10.0.0.255" || cfg.Port != 7 {
		t.Errorf("全局广播/端口: %s:%d", cfg.Bcast, cfg.Port)
	}
	if cfg.UIToken != "tok123" {
		t.Errorf("UIToken: %q", cfg.UIToken)
	}
	if got := cfg.allowList(); len(got) != 2 || got[0] != "zq" || got[1] != "tom" {
		t.Errorf("白名单: %v", got)
	}
}

func TestSeedFromEnvLegacySingleBot(t *testing.T) {
	t.Setenv("WC_BOT_ID", "bot_x")
	t.Setenv("WC_BOT_SECRET", "sec_x")
	cfg := SeedFromEnv()
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "bot_x" {
		t.Fatalf("兼容单机器人变量失败: %+v", cfg.Bots)
	}
}

func TestLoadConfigSeededPrefersFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// 文件存在时，环境变量不得覆盖文件内容
	t.Setenv("WOL_BCAST", "10.9.9.255")
	if err := os.WriteFile(path, []byte(`{"bots":[],"targets":[],"bcast":"172.16.0.255","port":9}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfigSeeded(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bcast != "172.16.0.255" {
		t.Errorf("文件应优先于环境变量: %s", cfg.Bcast)
	}

	// 文件不存在时走环境变量
	cfg2, err := LoadConfigSeeded(filepath.Join(dir, "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Bcast != "10.9.9.255" {
		t.Errorf("文件缺失时应读环境变量: %s", cfg2.Bcast)
	}
}

func newTestUI(t *testing.T, cfg *Config) (*uiServer, string) {
	t.Helper()
	st := NewStatusStore("")
	sup := NewSupervisor(cfg, st, "wss://invalid.local") // 不真正外连
	t.Cleanup(sup.Shutdown)
	return newUIServer(sup, st, filepath.Join(t.TempDir(), "config.json"), newRingBuf(100)), ""
}

func TestUIConfigSaveAndHotReload(t *testing.T) {
	ui, _ := newTestUI(t, &Config{Bcast: "192.168.1.255", Port: 9})

	// GET 初始配置
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	ui.withAuth(ui.handleConfig)(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /api/config: %d", rec.Code)
	}

	// POST 新配置（含坏行：空凭证应被剔除、MAC 应规范化）
	body := `{"bots":[{"label":"总部","id":"bot_a","secret":"sec_a"},{"label":"","id":"","secret":""}],
	          "targets":[{"name":"办公电脑","mac":"AA-BB-CC-DD-EE-FF","bcast":""}],
	          "bcast":"192.168.1.255","port":9,"ui_token":""}`
	req = httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(body))
	rec = httptest.NewRecorder()
	ui.withAuth(ui.handleConfig)(rec, req)
	if rec.Code != 200 {
		t.Fatalf("POST /api/config: %d body=%s", rec.Code, rec.Body.String())
	}

	cur := ui.sup.Current()
	if len(cur.Bots) != 1 || cur.Bots[0].Label != "总部" {
		t.Errorf("保存后机器人: %+v", cur.Bots)
	}
	if len(cur.Targets) != 1 || cur.Targets[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("保存后设备: %+v", cur.Targets)
	}
	// 落盘内容应可重新加载且一致
	back, err := LoadConfig(ui.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Bots) != 1 || len(back.Targets) != 1 {
		t.Errorf("落盘配置: %+v", back)
	}
	// 热重载后状态表应只剩新一代机器人
	snap := ui.st.snapshot()
	if snap["bots_total"].(int) != 1 {
		t.Errorf("热重载后 bots_total 应为 1: %v", snap["bots_total"])
	}
}

func TestUIConfigRejectsBadMAC(t *testing.T) {
	ui, _ := newTestUI(t, &Config{Bcast: "192.168.1.255", Port: 9})
	body := `{"bots":[],"targets":[{"name":"坏","mac":"zz:zz"}],"bcast":"192.168.1.255","port":9}`
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(body))
	rec := httptest.NewRecorder()
	ui.withAuth(ui.handleConfig)(rec, req)
	if rec.Code != 400 {
		t.Errorf("坏 MAC 应返回 400: %d", rec.Code)
	}
}

func TestUITokenAuth(t *testing.T) {
	ui, _ := newTestUI(t, &Config{Bcast: "192.168.1.255", Port: 9, UIToken: "tok123"})

	// 无令牌 → 401
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	ui.withAuth(ui.handleStatus)(rec, req)
	if rec.Code != 401 {
		t.Errorf("无令牌应 401: %d", rec.Code)
	}
	// 头带令牌 → 200
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Header.Set("X-WOL-Token", "tok123")
	rec = httptest.NewRecorder()
	ui.withAuth(ui.handleStatus)(rec, req)
	if rec.Code != 200 {
		t.Errorf("带头令牌应 200: %d", rec.Code)
	}
	// query 带令牌 → 200
	req = httptest.NewRequest(http.MethodGet, "/api/status?token=tok123", nil)
	rec = httptest.NewRecorder()
	ui.withAuth(ui.handleStatus)(rec, req)
	if rec.Code != 200 {
		t.Errorf("query 令牌应 200: %d", rec.Code)
	}
}

func TestUITestEndpointSendsPacket(t *testing.T) {
	ui, _ := newTestUI(t, &Config{
		Targets: []Target{{Name: "办公电脑", MAC: "aa:bb:cc:dd:ee:ff"}},
		Bcast:   "192.168.1.255", Port: 9,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(`{"name":"办公电脑"}`))
	rec := httptest.NewRecorder()
	ui.withAuth(ui.handleTest)(rec, req)
	if rec.Code != 200 {
		t.Fatalf("/api/test: %d", rec.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// 未配置爱快账号时应明确报错（而不是静默「成功」），说明唤醒流程被正确触发
	results := out["results"].([]any)
	r := results[0].(map[string]any)
	if r["error"] == "" {
		t.Errorf("未配置爱快账号时测试发包应返回错误说明: %s", rec.Body.String())
	}
}

func TestRingBuf(t *testing.T) {
	r := newRingBuf(3)
	for i := 0; i < 5; i++ {
		r.add(fmt.Sprintf("line%d", i))
	}
	got := r.get()
	if len(got) != 3 || got[0] != "line2" || got[2] != "line4" {
		t.Errorf("环形缓冲应保留最近 3 行: %v", got)
	}
}

func TestNormalizeListen(t *testing.T) {
	cases := map[string]string{"18080": ":18080", ":18080": ":18080", "0.0.0.0:18080": "0.0.0.0:18080", "": ":18080"}
	for in, want := range cases {
		if got := normalizeListen(in); got != want {
			t.Errorf("normalizeListen(%q)=%q 应为 %q", in, got, want)
		}
	}
}
