package gateway

import (
	"net/netip"
	"strings"
	"unicode"
)

// ValidListenHost reports whether raw is a single listen host (IP literal or ASCII hostname)
// without scheme, port, path, whitespace or other URL syntax. Callers may pass an IPv6 literal
// wrapped in "[]"; normalization is handled by the bind path.
func ValidListenHost(raw string) bool {
	raw = strings.TrimSpace(raw)
	host := raw
	if strings.HasPrefix(raw, "[") || strings.HasSuffix(raw, "]") {
		if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
			return false
		}
		host = raw[1 : len(raw)-1]
	}
	if host == "" {
		return false
	}
	if pre, zone, ok := strings.Cut(host, "%"); ok {
		// IPv6 zone 只允许接口名/数字等非分隔符字符；空白、斜杠或冒号会让 net.Listen 在
		// 启动时失败，而保存时又通过了校验。
		if pre == "" || zone == "" || strings.ContainsAny(zone, " \t\r\n/\\:[]%") {
			return false
		}
		if _, err := netip.ParseAddr(host); err != nil {
			return false
		}
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if strings.ContainsAny(host, ":[]/\\ \t\r\n") {
		return false
	}
	if strings.HasSuffix(host, ".") || len(host) > 253 {
		return false
	}
	// 失败的 IP 字面量（如 999.999.999.999、1.2.3）不能当 DNS 名保存，否则重启才失败。
	numericOnly := true
	for _, r := range host {
		if (r < '0' || r > '9') && r != '.' {
			numericOnly = false
			break
		}
	}
	if numericOnly {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-') {
				return false
			}
		}
	}
	return true
}

// ValidAPIKey reports whether key can be sent verbatim as an HTTP bearer/x-api-key credential.
// Empty is allowed (meaning "no key"/clear); non-empty values must not contain whitespace or
// control characters because HTTP trims outer whitespace and rejects control characters,
// which would make a saved token impossible to authenticate with.
func ValidAPIKey(key string) bool {
	if key == "" {
		return true
	}
	for _, r := range key {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
