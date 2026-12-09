package main

import (
	"bytes"
	"crypto/md5"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"
)

// ---------------------------------------------------------------- 爱快自带网络唤醒
//
// 容器在 doc_app_default 桥接网络里发出的定向广播包会被宿主机转发层丢弃
// （Linux 默认不转发定向广播），因此 UDP 广播可能到不了局域网。
// 这里改走爱快 Web 后台的同款接口（高级应用 → 网络唤醒）：
//   POST /Action/login  {username, passwd: md5(pass), pass: b64("salt_11"+pass)}
//   POST /Action/call   {"func_name":"wakeup","action":"wake_mac","param":{"mac":..}}
// 由爱快宿主进程亲自发包（即「爱快自带网络唤醒有效」的那条路径）。

func ikuaiTrimURL(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimRight(u, "/")
	if u == "" {
		return "https://192.168.1.1"
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "https://" + u
	}
	return u
}

func newIkuaiClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Timeout: 8 * time.Second,
		Jar:     jar,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // 爱快是自签证书
		},
	}
}

func ikuaiPost(client *http.Client, url string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	resp, err := client.Post(url, "application/json;charset=UTF-8", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 1<<16))
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// ikuaiLogin 登录爱快，成功返回保持会话的 client
func ikuaiLogin(client *http.Client, baseURL, user, pass string) error {
	sum := md5.Sum([]byte(pass))
	body := map[string]string{
		"username":          user,
		"passwd":            hex.EncodeToString(sum[:]),
		"pass":              base64.StdEncoding.EncodeToString([]byte("salt_11" + pass)),
		"remember_password": "true",
	}
	raw, err := ikuaiPost(client, ikuaiTrimURL(baseURL)+"/Action/login", body)
	if err != nil {
		return fmt.Errorf("连接爱快失败: %w", err)
	}
	var out struct {
		Result  int    `json:"Result"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		ErrMsg  string `json:"ErrMsg"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Code != 0 {
		return fmt.Errorf("爱快登录失败(code=%d): %s", out.Code, out.Message)
	}
	return nil
}

// ikuaiWakeMAC 调用爱快自带网络唤醒接口
func ikuaiWakeMAC(client *http.Client, baseURL, mac string) error {
	raw, err := ikuaiPost(client, ikuaiTrimURL(baseURL)+"/Action/call", map[string]any{
		"func_name": "wakeup",
		"action":    "wake_mac",
		"param":     map[string]string{"mac": mac},
	})
	if err != nil {
		return fmt.Errorf("调用爱快唤醒失败: %w", err)
	}
	var out struct {
		Result  int    `json:"Result"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		ErrMsg  string `json:"ErrMsg"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Code != 0 || (out.Result != 0 && out.Result != 10000 && out.Result != 30000) {
		return fmt.Errorf("爱快唤醒失败(Result=%d code=%d): %s", out.Result, out.Code, out.Message)
	}
	return nil
}

// wakeOne 发送 WOL：仅走爱快自带网络唤醒接口（复用宿主进程发包路径，已被验证有效）。
// 不再使用 UDP 广播（docker 桥接网络发出的定向广播会被宿主机转发层丢弃）。
func wakeOne(cfg *Config, t Target) (int, error) {
	if strings.TrimSpace(cfg.IkuaiUser) == "" {
		return 0, fmt.Errorf("未配置爱快管理账号，无法唤醒（请在 Web 配置页「全局设置」填写爱快管理地址/账号/密码）")
	}

	client := newIkuaiClient()
	if err := ikuaiLogin(client, cfg.IkuaiURL, cfg.IkuaiUser, cfg.IkuaiPass); err != nil {
		return 0, fmt.Errorf("爱快登录失败: %v", err)
	}
	if err := ikuaiWakeMAC(client, cfg.IkuaiURL, t.MAC); err != nil {
		return 0, fmt.Errorf("爱快唤醒失败: %v", err)
	}
	logf("爱快API唤醒成功 -> %s (%s)，魔术包已由宿主网络栈发出", t.Name, t.MAC)
	return 1, nil
}
