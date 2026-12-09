package main

// 纯标准库 WebSocket 客户端（客户端角色：发送帧必须掩码）
// 只需要支持企业微信长连接用到的能力：文本帧收发、ping/pong、close、分片。

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// 帧类型
const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// 单帧上限 4MB（企业微信消息远小于此，防异常数据打爆内存）
const maxPayload = 4 << 20

// WSConn 一条 WebSocket 连接
type WSConn struct {
	conn   net.Conn
	br     *bufio.Reader
	wmu    sync.Mutex
	closed bool
}

// WSDial 建立 WebSocket 连接（支持 ws:// 与 wss://）
func WSDial(rawURL string, timeout time.Duration) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("URL 解析失败: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return nil, fmt.Errorf("不支持的协议 %q（只支持 ws/wss）", u.Scheme)
	}

	addr := u.Host
	if u.Port() == "" {
		if scheme == "wss" {
			addr += ":443"
		} else {
			addr += ":80"
		}
	}

	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, fmt.Errorf("TCP 连接失败: %w", err)
	}

	if scheme == "wss" {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName: u.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.Handshake(); err != nil {
			conn.Close()
			return nil, fmt.Errorf("TLS 握手失败: %w", err)
		}
		conn = tlsConn
	}

	// --- HTTP Upgrade 握手 ---
	keyRaw := make([]byte, 16)
	if _, err := rand.Read(keyRaw); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyRaw)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}

	var req bytes.Buffer
	fmt.Fprintf(&req, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&req, "Host: %s\r\n", u.Host)
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&req, "Sec-WebSocket-Key: %s\r\n", key)
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	req.WriteString("User-Agent: ikuai-wol/1.0\r\n\r\n")

	conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write(req.Bytes()); err != nil {
		conn.Close()
		return nil, fmt.Errorf("发送握手请求失败: %w", err)
	}

	br := bufio.NewReader(conn)
	status, headers, err := readHTTPHeader(br)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if status != 101 {
		conn.Close()
		return nil, fmt.Errorf("握手被拒绝: HTTP %d", status)
	}

	sum := sha1.Sum([]byte(key + wsGUID))
	expect := base64.StdEncoding.EncodeToString(sum[:])
	if got := headers["sec-websocket-accept"]; got != expect {
		conn.Close()
		return nil, fmt.Errorf("Sec-WebSocket-Accept 校验失败（got %q）", got)
	}

	conn.SetDeadline(time.Time{})
	return &WSConn{conn: conn, br: br}, nil
}

// readHTTPHeader 读取并解析 HTTP 响应头
func readHTTPHeader(br *bufio.Reader) (int, map[string]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return 0, nil, fmt.Errorf("读取响应状态行失败: %w", err)
	}
	parts := strings.SplitN(strings.TrimSpace(line), " ", 3)
	if len(parts) < 2 {
		return 0, nil, fmt.Errorf("响应状态行异常: %q", line)
	}
	var status int
	if _, err := fmt.Sscanf(parts[1], "%d", &status); err != nil {
		return 0, nil, fmt.Errorf("响应状态码异常: %q", parts[1])
	}

	headers := map[string]string{}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return 0, nil, fmt.Errorf("读取响应头失败: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if i := strings.Index(line, ":"); i > 0 {
			headers[strings.ToLower(strings.TrimSpace(line[:i]))] = strings.TrimSpace(line[i+1:])
		}
	}
	return status, headers, nil
}

// SetReadDeadline 设置读超时（用于心跳超时检测）
func (c *WSConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

// WriteText 发送文本帧
func (c *WSConn) WriteText(s string) error {
	return c.writeFrame(opText, []byte(s))
}

func (c *WSConn) writeFrame(opcode int, data []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return errors.New("连接已关闭")
	}

	var buf bytes.Buffer
	buf.WriteByte(0x80 | byte(opcode)) // FIN=1

	var maskKey [4]byte
	if _, err := rand.Read(maskKey[:]); err != nil {
		return err
	}

	n := len(data)
	switch {
	case n < 126:
		buf.WriteByte(0x80 | byte(n))
	case n <= 0xFFFF:
		buf.WriteByte(0x80 | 126)
		_ = binary.Write(&buf, binary.BigEndian, uint16(n))
	default:
		buf.WriteByte(0x80 | 127)
		_ = binary.Write(&buf, binary.BigEndian, uint64(n))
	}
	buf.Write(maskKey[:])

	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = data[i] ^ maskKey[i%4]
	}
	buf.Write(masked)

	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := c.conn.Write(buf.Bytes())
	return err
}

// ReadMessage 读取一条完整消息；自动应答 ping、跳过 pong、处理分片
func (c *WSConn) ReadMessage() (int, []byte, error) {
	var fragOpcode int
	var fragBuf []byte

	for {
		var header [2]byte
		if _, err := io.ReadFull(c.br, header[:]); err != nil {
			return 0, nil, err
		}
		fin := header[0]&0x80 != 0
		opcode := int(header[0] & 0x0F)
		masked := header[1]&0x80 != 0
		length := int64(header[1] & 0x7F)

		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = int64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = int64(binary.BigEndian.Uint64(ext[:]))
		}
		if length < 0 || length > maxPayload {
			return 0, nil, fmt.Errorf("帧长度异常: %d", length)
		}

		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
				return 0, nil, err
			}
		}

		payload := make([]byte, length)
		if length > 0 {
			if _, err := io.ReadFull(c.br, payload); err != nil {
				return 0, nil, err
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i%4]
				}
			}
		}

		switch opcode {
		case opPing:
			_ = c.writeFrame(opPong, payload)
			continue
		case opPong:
			continue
		case opClose:
			return 0, nil, errors.New("服务端关闭连接")
		case opText, opBinary:
			if fin {
				return opcode, payload, nil
			}
			fragOpcode, fragBuf = opcode, payload
			continue
		case opContinuation:
			fragBuf = append(fragBuf, payload...)
			if fin {
				return fragOpcode, fragBuf, nil
			}
			continue
		default:
			continue
		}
	}
}

// Close 关闭连接（先尽力发 close 帧，再关闭底层连接）
func (c *WSConn) Close() error {
	c.wmu.Lock()
	alreadyClosed := c.closed
	c.wmu.Unlock()
	if alreadyClosed {
		return nil
	}
	_ = c.writeFrame(opClose, nil)

	c.wmu.Lock()
	c.closed = true
	c.wmu.Unlock()
	return c.conn.Close()
}
