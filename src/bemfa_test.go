package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------- MQTT 编解码

func TestMQTTConnectPacket(t *testing.T) {
	got := mqttConnectPacket("abc", 60)
	// 固定头 0x10 + 剩余长度 + 协议名 "MQTT" + level + flags + keepalive + clientID
	want := []byte{
		0x10, 0x0F,
		0x00, 0x04, 'M', 'Q', 'T', 'T',
		0x04, 0x02, 0x00, 0x3C,
		0x00, 0x03, 'a', 'b', 'c',
	}
	if string(got) != string(want) {
		t.Fatalf("CONNECT 字节不符:\n got=%v\nwant=%v", got, want)
	}
}

func TestMQTTSubscribePacket(t *testing.T) {
	got := mqttSubscribePacket(1, "diannao001")
	want := []byte{
		0x82, 0x0F, 0x00, 0x01,
		0x00, 0x0A, 'd', 'i', 'a', 'n', 'n', 'a', 'o', '0', '0', '1',
		0x00,
	}
	if string(got) != string(want) {
		t.Fatalf("SUBSCRIBE 字节不符:\n got=%v\nwant=%v", got, want)
	}
}

func TestMQTTPublishRoundTrip(t *testing.T) {
	raw := mqttPublishPacket("diannao001/set", "off")
	pkt, body, err := mqttReadPacket(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if pkt>>4 != 3 {
		t.Fatalf("类型应为 PUBLISH，得到 %#x", pkt)
	}
	topic, payload, ok := mqttParsePublish(pkt, body)
	if !ok || topic != "diannao001/set" || payload != "off" {
		t.Fatalf("解析结果不对: topic=%q payload=%q ok=%v", topic, payload, ok)
	}
}

func TestIsBemfaOnOff(t *testing.T) {
	for _, s := range []string{"on", "ON", "on#80", "open", "1", "打开"} {
		if !isBemfaOn(s) {
			t.Errorf("%q 应识别为开机", s)
		}
	}
	for _, s := range []string{"off", "OFF", "close", "0", "关机"} {
		if !isBemfaOff(s) {
			t.Errorf("%q 应识别为关闭", s)
		}
	}
	if isBemfaOn("off") || isBemfaOff("on") {
		t.Fatal("on/off 识别串了")
	}
}

// ---------------------------------------------------------------- 端到端：巴法云 → 唤醒

// fakeBroker 只实现本插件用到的握手：CONNECT/CONNACK、SUBSCRIBE/SUBACK、下发 PUBLISH、收 PUBLISH
type fakeBroker struct {
	ln      net.Listener
	mu      sync.Mutex
	pubbed  []string // 收到的 PUBLISH：topic\npayload
	onReady chan struct{}
}

func newFakeBroker(t *testing.T, topic, payload string) *fakeBroker {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBroker{ln: ln, onReady: make(chan struct{})}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// CONNECT
		if _, _, err := mqttReadPacket(conn); err != nil {
			return
		}
		_, _ = conn.Write([]byte{0x20, 0x02, 0x00, 0x00})
		// SUBSCRIBE
		if _, _, err := mqttReadPacket(conn); err != nil {
			return
		}
		_, _ = conn.Write([]byte{0x90, 0x03, 0x00, 0x01, 0x00})
		close(b.onReady)
		// 下发 on
		_, _ = conn.Write(mqttPublishPacket(topic, payload))
		// 继续读（心跳 / 回弹 off）
		for {
			_, body, err := mqttReadPacket(conn)
			if err != nil {
				return
			}
			tp, pl, ok := mqttParsePublish(0x30, body)
			if ok {
				b.mu.Lock()
				b.pubbed = append(b.pubbed, tp+"\n"+pl)
				b.mu.Unlock()
			}
		}
	}()
	return b
}

func (b *fakeBroker) publishes() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.pubbed...)
}

func TestBemfaWakeEndToEnd(t *testing.T) {
	// 假爱快：记录登录 + 唤醒调用
	var mu sync.Mutex
	var loginHits, wakeHits int
	ikuai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Action/login":
			mu.Lock()
			loginHits++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"message":"成功"}`))
		case "/Action/call":
			var req struct {
				FuncName string `json:"func_name"`
				Action   string `json:"action"`
				Param    struct {
					MAC string `json:"mac"`
				} `json:"param"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.FuncName == "wakeup" && req.Action == "wake_mac" && req.Param.MAC == "aa:bb:cc:dd:ee:ff" {
				wakeHits++
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"message":"Success"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ikuai.Close()

	broker := newFakeBroker(t, "diannao001", "on")
	defer broker.ln.Close()

	_, portStr, _ := net.SplitHostPort(broker.ln.Addr().String())
	port := 0
	for _, c := range portStr {
		port = port*10 + int(c-'0')
	}

	cfg := &Config{
		Targets:     []Target{{Name: "办公电脑", MAC: "AA-BB-CC-DD-EE-FF"}},
		BemfaEnable: true,
		BemfaUID:    "test-uid",
		BemfaTopic:  "diannao001",
		BemfaTarget: "办公电脑",
		BemfaServer: "127.0.0.1",
		BemfaPort:   port,
		BemfaTLS:    false,
		IkuaiURL:    ikuai.URL,
		IkuaiUser:   "admin",
		IkuaiPass:   "pass",
	}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	st := NewStatusStore("")
	st.SetBemfaConfig(true, cfg.BemfaServer, cfg.BemfaTopic)
	w := newBemfaWorker(cfg, st)
	stop := make(chan struct{})
	defer close(stop)
	go w.Run(stop)

	select {
	case <-broker.onReady:
	case <-time.After(5 * time.Second):
		t.Fatal("5 秒内没完成 MQTT 握手")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := wakeHits
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if loginHits == 0 {
		t.Fatal("没有调用爱快登录")
	}
	if wakeHits == 0 {
		t.Fatal("收到 on 后没有调用爱快网络唤醒")
	}

	// 3 秒后应回弹一条 off 到 topic/set
	time.Sleep(bemfaOffDelay + 1500*time.Millisecond)
	found := false
	for _, p := range broker.publishes() {
		if p == "diannao001/set\noff" {
			found = true
		}
	}
	if !found {
		t.Fatalf("没有回弹 off，收到: %v", broker.publishes())
	}
}

// ---------------------------------------------------------------- 巴法 TCP 协议端到端

type fakeTCPBroker struct {
	ln      net.Listener
	mu      sync.Mutex
	subLine string
	pubbed  []string
	ready   chan struct{}
}

func newFakeTCPBroker(t *testing.T, topic, msg string) *fakeTCPBroker {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeTCPBroker{ln: ln, ready: make(chan struct{})}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		b.mu.Lock()
		b.subLine = strings.TrimSpace(line)
		b.mu.Unlock()
		_, _ = fmt.Fprintf(conn, "cmd=1&res=1\r\n")
		close(b.ready)
		_, _ = fmt.Fprintf(conn, "cmd=2&uid=test-uid&topic=%s&msg=%s\r\n", topic, msg)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "ping" {
				_, _ = fmt.Fprintf(conn, "cmd=0&res=1\r\n")
				continue
			}
			if strings.Contains(line, "cmd=2") {
				b.mu.Lock()
				b.pubbed = append(b.pubbed, line)
				b.mu.Unlock()
			}
		}
	}()
	return b
}

func TestBemfaTCPEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var wakeHits int
	ikuai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Action/call" {
			mu.Lock()
			wakeHits++
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"code":0,"message":"Success"}`))
	}))
	defer ikuai.Close()

	broker := newFakeTCPBroker(t, "diannao001", "on")
	defer broker.ln.Close()

	_, portStr, _ := net.SplitHostPort(broker.ln.Addr().String())
	port := 0
	for _, c := range portStr {
		port = port*10 + int(c-'0')
	}

	cfg := &Config{
		Targets:     []Target{{Name: "办公电脑", MAC: "AA-BB-CC-DD-EE-FF"}},
		BemfaEnable: true,
		BemfaUID:    "test-uid",
		BemfaTopic:  "diannao001",
		BemfaTarget: "办公电脑",
		BemfaServer: "127.0.0.1",
		BemfaPort:   port,
		BemfaProto:  "tcp",
		IkuaiURL:    ikuai.URL,
		IkuaiUser:   "admin",
		IkuaiPass:   "pass",
	}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	st := NewStatusStore("")
	st.SetBemfaConfig(true, cfg.BemfaServer, cfg.BemfaTopic)
	w := newBemfaWorker(cfg, st)
	stop := make(chan struct{})
	defer close(stop)
	go w.Run(stop)

	select {
	case <-broker.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("5 秒内没完成 TCP 订阅")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := wakeHits
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	if wakeHits == 0 {
		mu.Unlock()
		t.Fatal("TCP 收到 on 后没有调用唤醒")
	}
	mu.Unlock()

	broker.mu.Lock()
	sub := broker.subLine
	broker.mu.Unlock()
	if !strings.Contains(sub, "cmd=1") || !strings.Contains(sub, "uid=test-uid") ||
		!strings.Contains(sub, "topic=diannao001") {
		t.Fatalf("订阅报文不对: %q", sub)
	}

	time.Sleep(bemfaOffDelay + 1500*time.Millisecond)
	broker.mu.Lock()
	defer broker.mu.Unlock()
	found := false
	for _, p := range broker.pubbed {
		if strings.Contains(p, "topic=diannao001/set") && strings.Contains(p, "msg=off") {
			found = true
		}
	}
	if !found {
		t.Fatalf("TCP 没有回弹 off，收到: %v", broker.pubbed)
	}
}
