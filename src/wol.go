package main

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// normalizeMAC 把 aa-bb-cc-dd-ee-ff / aabb.ccdd.eeff / AABBCCDDEEFF 统一成 aa:bb:cc:dd:ee:ff
func normalizeMAC(mac string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mac))
	repl := strings.NewReplacer("-", "", ":", "", ".", "", " ", "")
	m = repl.Replace(m)
	if len(m) != 12 {
		return "", fmt.Errorf("MAC 应为 12 位十六进制，当前 %q", mac)
	}
	if _, err := hex.DecodeString(m); err != nil {
		return "", fmt.Errorf("MAC 含非十六进制字符: %q", mac)
	}
	parts := make([]string, 6)
	for i := 0; i < 6; i++ {
		parts[i] = m[i*2 : i*2+2]
	}
	return strings.Join(parts, ":"), nil
}
