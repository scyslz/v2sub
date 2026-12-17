// Package sharelink renders v2ray client share links and subscription texts.
package sharelink

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"v2sub/internal/config"
)

// Node is a rendered client endpoint for one subscription.
type Node struct {
	Name      string `json:"name"`
	Protocol  string `json:"protocol"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	UUID      string `json:"uuid,omitempty"`
	AlterID   int    `json:"alter_id"`
	Network   string `json:"network"`
	TLS       bool   `json:"tls"`
	Path      string `json:"path,omitempty"`
	SNI       string `json:"sni,omitempty"`
	Remark    string `json:"remark"`
	Flow      string `json:"flow,omitempty"`
	Security  string `json:"security,omitempty"`
	Password  string `json:"password,omitempty"`
	Method    string `json:"method,omitempty"`     // shadowsocks cipher
	PublicKey string `json:"public_key,omitempty"` // reality publicKey
	ShortID   string `json:"short_id,omitempty"`   // reality shortId
	URI       string `json:"link"`
}

// expand replaces {PORT}, {NAME}, {IP}, {KEY} in s.
func expand(s string, port int, name, ip, key string) string {
	r := strings.NewReplacer(
		"{PORT}", strconv.Itoa(port),
		"{NAME}", name,
		"{IP}", ip,
		"{KEY}", key,
	)
	return r.Replace(s)
}

// ExpandTemplate expands placeholders in an arbitrary string.
func ExpandTemplate(s string, port int, name, ip, key string) string {
	return expand(s, port, name, ip, key)
}

// Render builds a Node from the client config with placeholders expanded.
func Render(c config.Client, name string, port int, ip, key string) (Node, error) {
	if port < 1 || port > 65535 {
		return Node{}, fmt.Errorf("端口 %d 超出范围 1-65535", port)
	}
	host := strings.TrimSpace(expand(c.Host, port, name, ip, key))
	if host == "" {
		return Node{}, fmt.Errorf("订阅 %q 的 client.host 渲染为空", name)
	}
	remark := expand(c.Remark, port, name, ip, key)
	if strings.TrimSpace(remark) == "" {
		remark = fmt.Sprintf("%s-%d", name, port)
	}
	n := Node{
		Name:     name,
		Protocol: c.Protocol,
		Host:     host,
		Port:     port,
		UUID:     strings.TrimSpace(expand(c.UUID, port, name, ip, key)),
		AlterID:  c.AlterID,
		Network:  strings.TrimSpace(expand(c.Network, port, name, ip, key)),
		TLS:      c.TLS,
		Path:     expand(c.Path, port, name, ip, key),
		SNI:      strings.TrimSpace(expand(c.SNI, port, name, ip, key)),
		Remark:   remark,
		Flow:     strings.TrimSpace(expand(c.Flow, port, name, ip, key)),
		Security: strings.TrimSpace(expand(c.Security, port, name, ip, key)),
		Password: strings.TrimSpace(expand(c.Password, port, name, ip, key)),
	}
	if n.Network == "" {
		n.Network = "tcp"
	}
	uri, err := n.Link()
	if err != nil {
		return Node{}, err
	}
	n.URI = uri
	return n, nil
}

// FromInbound renders a Node from a discovered server inbound. host is the
// public address (from the STUN mapping); repeat is ignored. The discovered
// protocol/credentials are used so reality and shadowsocks work.
func FromInbound(name, host string, port int, proto, uuid, password, method string,
	network, security, sni, publicKey, shortID, flow, path string) (Node, error) {
	if port < 1 || port > 65535 {
		return Node{}, fmt.Errorf("端口 %d 超出范围", port)
	}
	if strings.TrimSpace(host) == "" {
		return Node{}, fmt.Errorf("节点 %q 缺少公网地址", name)
	}
	n := Node{
		Name: name, Protocol: strings.ToLower(proto), Host: host, Port: port,
		UUID: uuid, Password: password, Method: method, Network: network,
		Security: security, SNI: sni, PublicKey: publicKey, ShortID: shortID,
		Flow: flow, Path: path, Remark: name + "-" + strconv.Itoa(port),
	}
	if n.Network == "" {
		n.Network = "tcp"
	}
	n.TLS = security == "tls" || security == "reality"
	uri, err := n.Link()
	if err != nil {
		return Node{}, err
	}
	n.URI = uri
	return n, nil
}

// Link renders the v2ray share link for the node.
func (n Node) Link() (string, error) {
	switch n.Protocol {
	case "vmess":
		if n.UUID == "" {
			return "", fmt.Errorf("vmess 节点 %q 缺少 uuid", n.Name)
		}
		// v2rayN-style vmess://base64(json)
		netType := n.Network
		headerType := ""
		if netType == "tcp" {
			headerType = "none"
		}
		if n.Security != "" && headerType == "" && netType == "tcp" {
			headerType = n.Security
		}
		payload := map[string]string{
			"v":    "2",
			"ps":   n.Remark,
			"add":  n.Host,
			"port": strconv.Itoa(n.Port),
			"id":   n.UUID,
			"aid":  strconv.Itoa(n.AlterID),
			"scy":  "auto",
			"net":  netType,
			"type": headerType,
			"host": "",
			"path": n.Path,
			"tls":  boolToTLS(n.TLS),
			"sni":  n.SNI,
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		return "vmess://" + base64.StdEncoding.EncodeToString(b), nil
	case "vless":
		if n.UUID == "" {
			return "", fmt.Errorf("vless 节点 %q 缺少 uuid", n.Name)
		}
		sec := n.Security
		if sec == "" {
			if n.TLS {
				sec = "tls"
			} else {
				sec = "none"
			}
		}
		q := url.Values{}
		q.Set("encryption", "none")
		q.Set("security", sec)
		if n.Network != "tcp" {
			q.Set("type", n.Network)
		}
		if n.Path != "" {
			q.Set("path", n.Path)
		}
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.Flow != "" {
			q.Set("flow", n.Flow)
		}
		if sec == "reality" {
			if n.PublicKey != "" {
				q.Set("pbk", n.PublicKey)
			}
			q.Set("sid", n.ShortID)
			if n.SNI != "" {
				q.Set("sni", n.SNI)
			}
		}
		u := url.URL{
			Scheme:   "vless",
			User:     url.User(n.UUID),
			Host:     net.JoinHostPort(n.Host, strconv.Itoa(n.Port)),
			RawQuery: q.Encode(),
			Fragment: n.Remark,
		}
		return u.String(), nil
	case "shadowsocks", "ss":
		if n.Password == "" {
			return "", fmt.Errorf("shadowsocks 节点 %q 缺少密码", n.Name)
		}
		method := n.Method
		if method == "" {
			method = "chacha20-ietf-poly1305"
		}
		// SIP002: ss://base64url(method:password)@host:port#remark
		userinfo := base64.RawURLEncoding.EncodeToString([]byte(method + ":" + n.Password))
		u := url.URL{
			Scheme:   "ss",
			User:     url.User(userinfo),
			Host:     net.JoinHostPort(n.Host, strconv.Itoa(n.Port)),
			Fragment: n.Remark,
		}
		return u.String(), nil
	case "trojan":
		pw := n.UUID
		if pw == "" {
			pw = n.Password
		}
		if pw == "" {
			return "", fmt.Errorf("trojan 节点 %q 缺少密码", n.Name)
		}
		q := url.Values{}
		if n.SNI != "" {
			q.Set("sni", n.SNI)
		}
		if n.Network != "tcp" {
			q.Set("type", n.Network)
		}
		if n.Path != "" {
			q.Set("path", n.Path)
		}
		u := url.URL{
			Scheme:   "trojan",
			User:     url.User(pw),
			Host:     net.JoinHostPort(n.Host, strconv.Itoa(n.Port)),
			RawQuery: q.Encode(),
			Fragment: n.Remark,
		}
		return u.String(), nil
	default:
		return "", fmt.Errorf("不支持的协议 %q", n.Protocol)
	}
}

func boolToTLS(b bool) string {
	if b {
		return "tls"
	}
	return ""
}

// HashHex returns the hex SHA-256 of s.
func HashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// EncodeSubscription wraps newline-joined links as standard Base64.
func EncodeSubscription(links []string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))
}

// DecodeSubscription is the inverse of EncodeSubscription (used in tests).
func DecodeSubscription(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	return string(b), err
}
