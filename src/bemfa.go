package main

// 小爱同学（巴法云）通道
//
// 巴法云把「主题」伪装成米家的第三方设备（主题名后三位决定类型：001 插座 / 006 开关），
// 米家绑定巴法账号后，小爱就能像控制插座一样控制它：
//
//	小爱「打开电脑」→ 米家云 → 巴法云 → 这里订阅到 on → 调爱快网络唤醒 → 电脑开机
//
// 传输支持两种（可自动切换）：
//   - MQTT 3.1.1 over TLS，bemfa.com:9503（默认，加密）
//   - 巴法 TCP 协议，bemfa.com:8344（明文，兼容按 TCP 类型创建的主题）
// 自动模式先试 MQTT；若主题订阅被拒（常见于主题建成 TCP 类型），自动退回 TCP。

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	bemfaDefaultServer = "bemfa.com"
	bemfaTLSPort       = 9503
	bemfaPlainPort     = 9501
	bemfaTCPPort       = 8344
	bemfaKeepAlive     = 60 // 秒，MQTT CONNECT 里声明
	bemfaPingEvery     = 40 * time.Second
	bemfaTCPPingEvery  = 30 * time.Second
	bemfaReadTimeout   = 95 * time.Second
	bemfaDialTimeout   = 10 * time.Second
	bemfaOffDelay      = 3 * time.Second // 唤醒后把开关状态回弹成 off
)

// errSubscribeRejected 主题订阅被服务器拒绝（主题不存在 / 类型不符 / 不属于该私钥）
var errSubscribeRejected = errors.New("订阅主题被拒绝")

// bemfaWorker 一个巴法云订阅连接；配置热重载时整代重建
type bemfaWorker struct {
	cfg *Config
	st  *StatusStore

	mu   sync.Mutex
	conn net.Conn
	// 当前会话使用的协议："mqtt" / "tcp"（发布消息时要用对格式）
	curProto string
	// 自动模式下如果 MQTT 不可用，记住改用 TCP，避免每次重连都白试一遍
	preferTCP atomic.Bool

	// 统计
	msgCount  int64
	wakeCount int64
}

func newBemfaWorker(cfg *Config, st *StatusStore) *bemfaWorker {
	return &bemfaWorker{cfg: cfg, st: st, curProto: cfg.BemfaProto}
}

func (w *bemfaWorker) host() string {
	host := strings.TrimSpace(w.cfg.BemfaServer)
	if host == "" {
		host = bemfaDefaultServer
	}
	return host
}

// mqttAddr MQTT 地址（默认 9503/9501，允许自定义端口）
func (w *bemfaWorker) mqttAddr() string {
	port := w.cfg.BemfaPort
	if port <= 0 || port == bemfaTCPPort {
		if w.cfg.BemfaTLS {
			port = bemfaTLSPort
		} else {
			port = bemfaPlainPort
		}
	}
	return net.JoinHostPort(w.host(), fmt.Sprint(port))
}

// tcpAddr 巴法 TCP 协议地址：固定 8344，除非用户特意配了别的端口
func (w *bemfaWorker) tcpAddr() string {
	port := w.cfg.BemfaPort
	if port <= 0 || port == bemfaTLSPort || port == bemfaPlainPort {
		port = bemfaTCPPort
	}
	return net.JoinHostPort(w.host(), fmt.Sprint(port))
}

// Run 带退避的重连循环，直到 stop 关闭
func (w *bemfaWorker) Run(stop <-chan struct{}) {
	backoff := 1
	for {
		select {
		case <-stop:
			return
		default:
		}

		err := w.session(stop)
		if err != nil {
			logf("[小爱] 连接结束: %v", err)
			w.st.SetBemfaError(err.Error())
		}
		w.setConnected(false)

		select {
		case <-stop:
			return
		case <-time.After(time.Duration(backoff) * time.Second):
		}
		backoff *= 2
		if backoff > 60 {
			backoff = 60
		}
	}
}

// session 按配置选择协议；auto 模式下 MQTT 订阅被拒时自动退回 TCP
func (w *bemfaWorker) session(stop <-chan struct{}) error {
	switch strings.ToLower(strings.TrimSpace(w.cfg.BemfaProto)) {
	case "tcp":
		return w.sessionTCP(stop)
	case "mqtt":
		return w.sessionMQTT(stop)
	}

	if w.preferTCP.Load() {
		return w.sessionTCP(stop)
	}
	err := w.sessionMQTT(stop)
	if err != nil && errors.Is(err, errSubscribeRejected) {
		logf("[小爱] MQTT 订阅被拒，自动改用巴法 TCP 协议(8344)重试…")
		return w.sessionTCP(stop)
	}
	return err
}

// closeOnStop 收到退出/换代信号时主动断开，让读循环立刻退出
func closeOnStop(conn net.Conn, stop <-chan struct{}) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-stop:
			_ = conn.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// ---------------------------------------------------------------- MQTT 会话

// sessionMQTT 建立一次 MQTT 连接并处理消息，直到出错返回
func (w *bemfaWorker) sessionMQTT(stop <-chan struct{}) error {
	addr := w.mqttAddr()
	logf("[小爱] 正在连接巴法云 %s（MQTT/%s，主题 %s）…", addr, tlsLabel(w.cfg.BemfaTLS), w.cfg.BemfaTopic)

	d := net.Dialer{Timeout: bemfaDialTimeout}
	var conn net.Conn
	var err error
	if w.cfg.BemfaTLS {
		conn, err = tls.DialWithDialer(&d, "tcp", addr, &tls.Config{
			ServerName: w.host(),
			MinVersion: tls.VersionTLS12,
		})
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	defer conn.Close()
	defer closeOnStop(conn, stop)()

	w.attach(conn, "mqtt")
	defer w.detach()

	// 握手阶段给 15 秒上限
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	uid := strings.TrimSpace(w.cfg.BemfaUID)
	if _, err := conn.Write(mqttConnectPacket(uid, bemfaKeepAlive)); err != nil {
		return fmt.Errorf("发送 CONNECT 失败: %w", err)
	}
	pkt, body, err := mqttReadPacket(conn)
	if err != nil {
		return fmt.Errorf("读取 CONNACK 失败: %w", err)
	}
	if pkt>>4 != 2 {
		return fmt.Errorf("CONNACK 类型异常: %#x", pkt)
	}
	if len(body) >= 2 && body[1] != 0 {
		return fmt.Errorf("巴法云拒绝连接，返回码 %d（检查私钥/端口）", body[1])
	}

	topic := strings.TrimSpace(w.cfg.BemfaTopic)
	if _, err := conn.Write(mqttSubscribePacket(1, topic)); err != nil {
		return fmt.Errorf("发送 SUBSCRIBE 失败: %w", err)
	}
	pkt, body, err = mqttReadPacket(conn)
	if err != nil {
		return fmt.Errorf("读取 SUBACK 失败: %w", err)
	}
	if pkt>>4 != 9 {
		return fmt.Errorf("SUBACK 类型异常: %#x", pkt)
	}
	if len(body) >= 3 && body[2] == 0x80 {
		return fmt.Errorf("%w：MQTT 拒绝订阅 %q（主题不存在、不属于该私钥，或主题建成 TCP 类型）",
			errSubscribeRejected, topic)
	}

	_ = conn.SetDeadline(time.Time{})
	logf("[小爱] ✅ 已连接并订阅 %s（MQTT），可以小爱语音控了", topic)
	w.setConnected(true)
	w.st.SetBemfaProto("mqtt")
	w.st.SetBemfaSubscribed(true)

	// 心跳
	pingStop := make(chan struct{})
	defer close(pingStop)
	go w.mqttPingLoop(conn, pingStop)

	// 读循环
	for {
		_ = conn.SetReadDeadline(time.Now().Add(bemfaReadTimeout))
		pkt, body, err := mqttReadPacket(conn)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return fmt.Errorf("心跳超时（%s 无数据）", bemfaReadTimeout)
			}
			return err
		}
		switch pkt >> 4 {
		case 3: // PUBLISH
			t, payload, ok := mqttParsePublish(pkt, body)
			if !ok {
				continue
			}
			w.handleMessage(t, payload)
		case 13: // PINGRESP
		case 9: // SUBACK
		}
	}
}

func (w *bemfaWorker) mqttPingLoop(conn net.Conn, stop <-chan struct{}) {
	t := time.NewTicker(bemfaPingEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write([]byte{0xC0, 0x00}); err != nil {
				logf("[小爱] 心跳发送失败: %v", err)
				_ = conn.Close()
				return
			}
			_ = conn.SetWriteDeadline(time.Time{})
		}
	}
}

// ---------------------------------------------------------------- 巴法 TCP 会话

// sessionTCP 巴法原生 TCP 协议（明文，8344）：cmd=1 订阅 / cmd=2 发布 / ping 心跳
func (w *bemfaWorker) sessionTCP(stop <-chan struct{}) error {
	addr := w.tcpAddr()
	logf("[小爱] 正在连接巴法云 %s（TCP，主题 %s）…", addr, w.cfg.BemfaTopic)

	conn, err := net.DialTimeout("tcp", addr, bemfaDialTimeout)
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	defer conn.Close()
	defer closeOnStop(conn, stop)()

	w.attach(conn, "tcp")
	defer w.detach()

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	uid := strings.TrimSpace(w.cfg.BemfaUID)
	topic := strings.TrimSpace(w.cfg.BemfaTopic)
	if _, err := fmt.Fprintf(conn, "cmd=1&uid=%s&topic=%s\r\n", uid, topic); err != nil {
		return fmt.Errorf("发送订阅失败: %w", err)
	}

	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("读取订阅结果失败: %w", err)
	}
	if !strings.Contains(line, "res=1") {
		return fmt.Errorf("%w：TCP 订阅 %q 失败（%s）", errSubscribeRejected, topic, strings.TrimSpace(line))
	}

	_ = conn.SetDeadline(time.Time{})
	w.preferTCP.Store(true)
	logf("[小爱] ✅ 已连接并订阅 %s（TCP），可以小爱语音控了", topic)
	w.setConnected(true)
	w.st.SetBemfaProto("tcp")
	w.st.SetBemfaSubscribed(true)

	pingStop := make(chan struct{})
	defer close(pingStop)
	go w.tcpPingLoop(conn, pingStop)

	for {
		_ = conn.SetReadDeadline(time.Now().Add(bemfaReadTimeout))
		line, err := br.ReadString('\n')
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return fmt.Errorf("心跳超时（%s 无数据）", bemfaReadTimeout)
			}
			return err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if msg := kvValue(line, "msg"); msg != "" {
			w.handleMessage(kvValue(line, "topic"), msg)
		}
	}
}

func (w *bemfaWorker) tcpPingLoop(conn net.Conn, stop <-chan struct{}) {
	t := time.NewTicker(bemfaTCPPingEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write([]byte("ping\r\n")); err != nil {
				logf("[小爱] 心跳发送失败: %v", err)
				_ = conn.Close()
				return
			}
			_ = conn.SetWriteDeadline(time.Time{})
		}
	}
}

// kvValue 解析 TCP 协议里的 k=v&k=v 行
func kvValue(line, key string) string {
	for _, part := range strings.Split(line, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// ---------------------------------------------------------------- 连接登记

func (w *bemfaWorker) attach(conn net.Conn, proto string) {
	w.mu.Lock()
	w.conn = conn
	w.curProto = proto
	w.mu.Unlock()
}

func (w *bemfaWorker) detach() {
	w.mu.Lock()
	w.conn = nil
	w.mu.Unlock()
}

func (w *bemfaWorker) setConnected(v bool) {
	w.st.SetBemfaConnected(v)
	if !v {
		w.st.SetBemfaSubscribed(false)
	}
}

// ---------------------------------------------------------------- 消息处理

// handleMessage 收到巴法云推给主题的消息
func (w *bemfaWorker) handleMessage(topic, payload string) {
	msg := strings.TrimSpace(payload)
	w.msgCount++
	w.st.SetBemfaMessage(msg)
	logf("[小爱] 收到 %s = %q", topic, msg)

	switch {
	case isBemfaOn(msg):
		w.wake()
	case isBemfaOff(msg):
		logf("[小爱] 收到关闭指令，当前版本只做开机，忽略")
	default:
		logf("[小爱] 未识别的消息 %q，忽略", msg)
	}
}

func isBemfaOn(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	if m == "on" || m == "open" || m == "1" || m == "true" || m == "开机" || m == "打开" {
		return true
	}
	return strings.HasPrefix(m, "on#") // 灯/风扇/空调带参数时
}

func isBemfaOff(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	return m == "off" || m == "close" || m == "0" || m == "false" || m == "关机" || m == "关闭"
}

// wake 按配置挑一台设备唤醒
func (w *bemfaWorker) wake() {
	cfg := w.cfg

	var target Target
	name := strings.TrimSpace(cfg.BemfaTarget)
	switch {
	case name != "":
		hit := cfg.findTarget(name)
		if len(hit) == 0 {
			msg := fmt.Sprintf("没找到设备「%s」，请检查「小爱同学」里的唤醒设备名", name)
			logf("[小爱] ❌ %s", msg)
			w.st.SetBemfaError(msg)
			return
		}
		target = hit[0]
	case len(cfg.Targets) == 1:
		target = cfg.Targets[0]
	case len(cfg.Targets) == 0:
		logf("[小爱] ❌ 还没登记任何设备，无法唤醒")
		return
	default:
		logf("[小爱] ❌ 登记了多台设备但没指定「唤醒设备」，请到配置页选一台")
		return
	}

	if _, err := wakeOne(cfg, target); err != nil {
		logf("[小爱] ❌ 唤醒 %s 失败: %v", target.Name, err)
		w.st.SetBemfaError(err.Error())
		return
	}

	w.wakeCount++
	w.st.AddWake()
	w.st.SetBemfaWake()
	logf("[小爱] ✅ 语音唤醒成功 -> %s (%s)", target.Name, target.MAC)

	// 米家的开关会停在「开」，3 秒后推一条 off 让它回弹，不然下次语音会变成「关闭」
	go func(topic string) {
		time.Sleep(bemfaOffDelay)
		w.publish(topic+"/set", "off")
	}(strings.TrimSpace(cfg.BemfaTopic))
}

// publish 发送一条消息（topic 建议带 /set 后缀，才会推给米家）
func (w *bemfaWorker) publish(topic, payload string) {
	w.mu.Lock()
	conn := w.conn
	proto := w.curProto
	w.mu.Unlock()
	if conn == nil {
		logf("[小爱] 发布失败：连接未建立")
		return
	}

	var packet []byte
	if proto == "tcp" {
		packet = []byte(fmt.Sprintf("cmd=2&uid=%s&topic=%s&msg=%s\r\n",
			strings.TrimSpace(w.cfg.BemfaUID), topic, payload))
	} else {
		packet = mqttPublishPacket(topic, payload)
	}

	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(packet); err != nil {
		logf("[小爱] 发布 %s 失败: %v", topic, err)
	}
	_ = conn.SetWriteDeadline(time.Time{})
}

// ---------------------------------------------------------------- 最小 MQTT 编解码

func mqttRemainingLen(n int) []byte {
	var out []byte
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		out = append(out, d)
		if n == 0 {
			return out
		}
	}
}

func mqttStr(s string) []byte {
	b := make([]byte, 2+len(s))
	binary.BigEndian.PutUint16(b, uint16(len(s)))
	copy(b[2:], s)
	return b
}

func mqttPacket(header byte, body []byte) []byte {
	out := make([]byte, 0, 1+4+len(body))
	out = append(out, header)
	out = append(out, mqttRemainingLen(len(body))...)
	return append(out, body...)
}

func mqttConnectPacket(clientID string, keepAlive int) []byte {
	var body []byte
	body = append(body, mqttStr("MQTT")...)
	body = append(body, 0x04) // 协议级别 3.1.1
	body = append(body, 0x02) // clean session
	body = append(body, byte(keepAlive>>8), byte(keepAlive))
	body = append(body, mqttStr(clientID)...)
	return mqttPacket(0x10, body)
}

func mqttSubscribePacket(packetID uint16, topic string) []byte {
	body := []byte{byte(packetID >> 8), byte(packetID)}
	body = append(body, mqttStr(topic)...)
	body = append(body, 0x00) // QoS 0
	return mqttPacket(0x82, body)
}

func mqttPublishPacket(topic, payload string) []byte {
	body := append(mqttStr(topic), []byte(payload)...)
	return mqttPacket(0x30, body) // QoS 0，不重发
}

func mqttReadPacket(r io.Reader) (byte, []byte, error) {
	var h [1]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	mult, val := 1, 0
	for i := 0; i < 4; i++ {
		var b [1]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, nil, err
		}
		val += int(b[0]&0x7F) * mult
		if b[0]&0x80 == 0 {
			break
		}
		mult *= 128
	}
	body := make([]byte, val)
	if val > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return 0, nil, err
		}
	}
	return h[0], body, nil
}

// mqttParsePublish 解析 PUBLISH：主题 + 负载（QoS0/1 都兼容）
func mqttParsePublish(header byte, body []byte) (string, string, bool) {
	if len(body) < 2 {
		return "", "", false
	}
	tlen := int(binary.BigEndian.Uint16(body[:2]))
	if len(body) < 2+tlen {
		return "", "", false
	}
	topic := string(body[2 : 2+tlen])
	rest := body[2+tlen:]
	qos := (header >> 1) & 0x03
	if qos > 0 {
		if len(rest) < 2 {
			return "", "", false
		}
		rest = rest[2:] // 跳过 packet id
	}
	return topic, string(rest), true
}

func tlsLabel(on bool) string {
	if on {
		return "TLS"
	}
	return "明文"
}
