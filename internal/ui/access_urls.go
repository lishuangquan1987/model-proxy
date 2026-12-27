//go:build !js

package ui

import (
	"net"
	"sort"
	"strconv"
	"strings"
)

// interfaceAddrsForUI 可在测试中替换，用于稳定验证通配监听地址的展示。
var interfaceAddrsForUI = net.InterfaceAddrs

// accessBaseURLs 返回当前监听地址下可供客户端使用的网关根地址。
// 具体监听地址（含回环）保持单个；监听 0.0.0.0/:: 时列出本机所有可用的非回环单播 IP，
// 避免把仅内部使用的 127.0.0.1 当成局域网接入地址。没有任何非回环 IP 时才回退回环。
func (a *App) accessBaseURLs() []string {
	host := strings.TrimSpace(a.state.Gateway.Host)
	port := a.state.Gateway.Port
	if host == "" || port <= 0 {
		return []string{a.opts.BaseURL}
	}
	host = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(host), "]"), "[")
	switch strings.ToLower(host) {
	case "0.0.0.0":
		return localAccessURLs(host, port)
	case "::":
		return localAccessURLs(host, port)
	default:
		return []string{"http://" + net.JoinHostPort(host, strconv.Itoa(port))}
	}
}

func localAccessURLs(wildcardHost string, port int) []string {
	addrs, err := interfaceAddrsForUI()
	if err != nil {
		addrs = nil
	}
	seen := make(map[string]struct{})
	ips := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		default:
			continue
		}
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			continue
		}
		if wildcardHost == "0.0.0.0" && ip.To4() == nil {
			continue
		}
		ipText := ip.String()
		if _, ok := seen[ipText]; ok {
			continue
		}
		seen[ipText] = struct{}{}
		ips = append(ips, ipText)
	}
	if len(ips) == 0 {
		ips = []string{"127.0.0.1"}
		if wildcardHost == "::" {
			ips[0] = "::1"
		}
	}
	sort.Strings(ips)
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, "http://"+net.JoinHostPort(ip, strconv.Itoa(port)))
	}
	return out
}

func (a *App) openaiBaseURLs(providerID string) []string {
	bases := a.accessBaseURLs()
	out := make([]string, 0, len(bases))
	for _, base := range bases {
		out = append(out, base+"/"+providerID+"/v1")
	}
	return out
}

func (a *App) anthropicBaseURLs(providerID string) []string {
	bases := a.accessBaseURLs()
	out := make([]string, 0, len(bases))
	for _, base := range bases {
		out = append(out, base+"/"+providerID)
	}
	return out
}
