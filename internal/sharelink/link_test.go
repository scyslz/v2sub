package sharelink

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"v2sub/internal/config"
)

func vmessClient() config.Client {
	return config.Client{
		Protocol: "vmess", Host: "vpn.{NAME}.example.com", UUID: "11111111-2222-3333-4444-555555555555",
		AlterID: 0, Network: "ws", TLS: true, Path: "/ray-{PORT}", SNI: "sni.example.com", Remark: "nas-{PORT}-{NAME}",
	}
}

func TestRenderVMessLink(t *testing.T) {
	n, err := Render(vmessClient(), "nas", 45678, "203.0.113.10", "s-abc")
	if err != nil {
		t.Fatal(err)
	}
	if n.Host != "vpn.nas.example.com" || n.Remark != "nas-45678-nas" || n.Path != "/ray-45678" || n.Port != 45678 {
		t.Fatalf("node: %+v", n)
	}
	if !strings.HasPrefix(n.URI, "vmess://") {
		t.Fatalf("link: %s", n.URI)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(n.URI, "vmess://"))
	if err != nil {
		t.Fatalf("decode vmess payload: %v", err)
	}
	var p map[string]string
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p["add"] != "vpn.nas.example.com" || p["port"] != "45678" || p["id"] != "11111111-2222-3333-4444-555555555555" ||
		p["net"] != "ws" || p["path"] != "/ray-45678" || p["tls"] != "tls" || p["ps"] != "nas-45678-nas" || p["v"] != "2" {
		t.Errorf("vmess payload: %v", p)
	}
}

func TestRenderVLESSTrojan(t *testing.T) {
	n, err := Render(config.Client{
		Protocol: "vless", Host: "vpn.example.com", UUID: "uuid-1", TLS: true, Network: "ws",
		Path: "/ws", SNI: "sni.example.com", Remark: "v-{PORT}", Flow: "xtls-rprx-vision",
	}, "v", 8443, "", "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(n.URI)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "vless" || u.User.Username() != "uuid-1" || u.Host != "vpn.example.com:8443" || u.Fragment != "v-8443" {
		t.Errorf("vless url: %s", n.URI)
	}
	q := u.Query()
	if q.Get("security") != "tls" || q.Get("type") != "ws" || q.Get("path") != "/ws" || q.Get("sni") != "sni.example.com" || q.Get("flow") != "xtls-rprx-vision" {
		t.Errorf("vless query: %v", q)
	}

	n, err = Render(config.Client{
		Protocol: "trojan", Host: "vpn.example.com", Password: "pw", Network: "tcp", SNI: "sni.example.com", Remark: "t-{PORT}", TLS: true,
	}, "t", 9443, "", "")
	if err != nil {
		t.Fatal(err)
	}
	u, err = url.Parse(n.URI)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "trojan" || u.User.Username() != "pw" || u.Host != "vpn.example.com:9443" || u.Query().Get("sni") != "sni.example.com" {
		t.Errorf("trojan url: %s", n.URI)
	}
}

func TestRenderErrors(t *testing.T) {
	if _, err := Render(vmessClient(), "n", 0, "", ""); err == nil {
		t.Error("port 0 should fail")
	}
	if _, err := Render(vmessClient(), "n", 70000, "", ""); err == nil {
		t.Error("port 70000 should fail")
	}
	if _, err := Render(config.Client{Protocol: "vmess", Host: "h", UUID: ""}, "n", 1, "", ""); err == nil {
		t.Error("missing uuid should fail")
	}
	if _, err := Render(config.Client{Protocol: "trojan", Host: "h"}, "n", 1, "", ""); err == nil {
		t.Error("missing trojan password should fail")
	}
	if _, err := Render(config.Client{Protocol: "vmess", Host: "  ", UUID: "u"}, "n", 1, "", ""); err == nil {
		t.Error("blank host should fail")
	}
	// Remark defaults when blank.
	n, err := Render(config.Client{Protocol: "vmess", Host: "h", UUID: "u", Remark: ""}, "nas", 443, "", "")
	if err != nil || n.Remark != "nas-443" {
		t.Errorf("default remark: %+v %v", n, err)
	}
	// IPv6 host gets brackets in URL-based protocols.
	n, err = Render(config.Client{Protocol: "vless", Host: "2001:db8::1", UUID: "u"}, "v6", 443, "", "")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(n.URI)
	if u.Host != "[2001:db8::1]:443" {
		t.Errorf("ipv6 host: %s", n.URI)
	}
}

func TestSubscriptionEncodeDecode(t *testing.T) {
	links := []string{"vmess://abc", "vless://def"}
	enc := EncodeSubscription(links)
	dec, err := DecodeSubscription(enc)
	if err != nil {
		t.Fatal(err)
	}
	if dec != "vmess://abc\nvless://def" {
		t.Errorf("decoded: %q", dec)
	}
}

func TestHashHex(t *testing.T) {
	if len(HashHex("x")) != 64 {
		t.Error("hash should be 64 hex chars")
	}
}

func TestRealityAndShadowsocksLinks(t *testing.T) {
	rv, err := FromInbound("rv", "1.2.3.4", 443, "vless", "uuid-1", "", "", "tcp", "reality", "www.microsoft.com", "pk123", "sid", "xtls-rprx-vision", "")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(rv.URI)
	if u.Scheme != "vless" || u.Query().Get("security") != "reality" || u.Query().Get("pbk") != "pk123" || u.Query().Get("sid") != "sid" || u.Query().Get("flow") != "xtls-rprx-vision" {
		t.Errorf("reality link: %s", rv.URI)
	}
	ss, err := FromInbound("ss", "1.2.3.4", 10445, "shadowsocks", "", "pw", "chacha20-ietf-poly1305", "tcp", "", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ss.URI, "ss://") || !strings.Contains(ss.URI, "@1.2.3.4:10445") {
		t.Errorf("ss link: %s", ss.URI)
	}
}
