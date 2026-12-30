package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// SearchConfig 只允许部署方指定出站地址，浏览器和聊天消息只能提交关键词。
type SearchConfig struct {
	Provider       string `yaml:"provider"`
	Endpoint       string `yaml:"endpoint" json:"-"`
	Proxy          string `yaml:"proxy" json:"-"`
	APIKey         string `yaml:"api_key" json:"-"`
	Limit          int    `yaml:"limit"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	Summarize      bool   `yaml:"summarize"`
}

func (c SearchConfig) Validate() error {
	if c.Proxy != "" && !searchURL(c.Proxy, true) {
		return errors.New("search.proxy 需要 HTTP、HTTPS 或 SOCKS5 代理地址和端口")
	}
	switch c.Provider {
	case "", "off":
		return nil
	case "searxng":
		if !searchURL(c.Endpoint, false) {
			return errors.New("search.endpoint 需要完整的 HTTP(S) 搜索地址，不能包含认证或查询参数")
		}
	case "brave":
		if strings.TrimSpace(c.APIKey) == "" || strings.ContainsAny(c.APIKey, "\r\n") {
			return errors.New("search.api_key 需要有效的 Brave Search API 密钥")
		}
	default:
		return errors.New("search.provider 仅支持 off、searxng 或 brave")
	}
	if c.Limit < 1 || c.Limit > 10 {
		return errors.New("search.limit 范围为 1 到 10")
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 60 {
		return errors.New("search.timeout_seconds 范围为 1 到 60")
	}
	return nil
}

func searchURL(raw string, proxy bool) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if u.Port() != "" {
		p, e := strconv.Atoi(u.Port())
		if e != nil || p < 1 || p > 65535 {
			return false
		}
	}
	http := u.Scheme == "http" || u.Scheme == "https"
	if !proxy {
		return http && u.User == nil
	}
	return (http || u.Scheme == "socks5" || u.Scheme == "socks5h") && u.Port() != "" && (u.Path == "" || u.Path == "/")
}
