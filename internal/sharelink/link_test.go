package sharelink

import (
	"net/url"
	"strings"
	"testing"
)

func TestRealityAndShadowsocksLinks(t *testing.T) {
	rv, err := FromInbound("rv", "1.2.3.4", 443, "vless", "uuid-1", "", "", "tcp", "reality", "sni.example", "pk123", "sid", "xtls-rprx-vision", "")
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	if u, err := url.Parse(rv.URI); err != nil {
		t.Fatal(err)
	} else {
		q = u.Query()
	}
	if q.Get("security") != "reality" || q.Get("pbk") != "pk123" || q.Get("flow") != "xtls-rprx-vision" {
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
