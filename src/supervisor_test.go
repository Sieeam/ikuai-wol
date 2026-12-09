package main

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"net"
	"strings"
	"testing"
	"time"
)

// 本地 mock WebSocket 服务器：完成握手后保持连接，不主动发帧，
// 模拟「企微长连接已建立、读循环卡住等待」的真实场景。
// 用于验证 Apply 换代时不会因为旧连接读循环阻塞而卡死保存请求。
func startMockWS(t *testing.T) (addr string, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = ln.Addr().String()

	done := make(chan struct{})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				// 读 HTTP 握手请求
				var key string
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					if strings.HasPrefix(strings.ToLower(line), "sec-websocket-key:") {
						key = strings.TrimSpace(line[len("sec-websocket-key:"):])
					}
					if line == "" {
						break
					}
				}
				if key == "" {
					return
				}
				accept := base64.StdEncoding.EncodeToString(sha1Sum(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
				resp := "HTTP/1.1 101 Switching Protocols\r\n" +
					"Upgrade: websocket\r\nConnection: Upgrade\r\n" +
					"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
				if _, err := conn.Write([]byte(resp)); err != nil {
					return
				}
				// 握手后保持连接，阻塞读（不主动断），模拟卡住的读循环
				buf := make([]byte, 4096)
				for {
					if _, err := conn.Read(buf); err != nil {
						return
					}
				}
			}(c)
		}
	}()

	closeFn = func() {
		close(done)
		_ = ln.Close()
	}
	return addr, closeFn
}

func sha1Sum(s string) []byte {
	h := sha1.Sum([]byte(s))
	return h[:]
}

// TestApplyDoesNotBlockOnActiveConnection 复现「保存卡死」场景：
// 先建立一条活跃长连接（读循环阻塞），再 Apply 换代，Apply 必须在极短时间内返回。
func TestApplyDoesNotBlockOnActiveConnection(t *testing.T) {
	addr, closeFn := startMockWS(t)
	defer closeFn()

	wsURL := "ws://" + addr
	st := NewStatusStore("")
	cfg := &Config{
		Bots: []BotCred{{Label: "b1", ID: "bot_1", Secret: "sec_1"}},
	}
	sup := NewSupervisor(cfg, st, wsURL)

	// 等待连接真正建立（握手完成、进入读循环）
	deadline := time.Now().Add(3 * time.Second)
	connected := 0
	for time.Now().Before(deadline) {
		if snap := st.snapshot(); snap["bots_connected"] != nil {
			connected = snap["bots_connected"].(int)
		}
		if connected > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if connected == 0 {
		t.Fatalf("mock 连接未建立（bots_connected=0），无法复现场景")
	}

	// 换代：Apply 必须在 2 秒内返回（原先会卡 90s）
	start := time.Now()
	done := make(chan struct{})
	go func() {
		sup.Apply(&Config{Bots: []BotCred{{Label: "b2", ID: "bot_2", Secret: "sec_2"}}})
		close(done)
	}()

	select {
	case <-done:
		elapsed := time.Since(start)
		if elapsed > 2*time.Second {
			t.Fatalf("Apply 阻塞了 %v，保存请求会被卡死", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Apply 超过 2 秒未返回：热重载仍会卡死保存请求")
	}

	sup.Shutdown()
}
