package service

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"v2sub/internal/config"
)

func TestAutoMatchFlow(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"key":"k1","name":"rv","enable":true,"targetPort":10443,"targetAddresses":["192.168.1.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:17974"}},
			{"key":"k2","name":"nope","enable":true,"targetPort":9999,"state":{"status":"ok","publicAddr":"1.2.3.4:18000"}}
		]`))
	}))
	defer up.Close()
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "template.json")
	proxy := filepath.Join(dir, "xray.json")
	_ = os.WriteFile(tmpl, []byte(`{"inbounds":[{"port":{PORT},"protocol":"vmess","settings":{"clients":[{"id":"x"}]}}],"outbounds":[{"protocol":"freedom"}]}`), 0600)
	_ = os.WriteFile(proxy, []byte(`{"inbounds":[{"tag":"rv","port":10443,"protocol":"vless","settings":{"clients":[{"id":"u1"}]}}]}`), 0600)
	cfg, err := config.Parse([]byte(`
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + filepath.Join(dir, "out") + `"
provider:
  name: gately
  url: "` + up.URL + `"
v2ray:
  template_file: "` + tmpl + `"
discover_server_ports: true
config_files: ["` + proxy + `"]
`))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	st, ok := svc.Subscription("rv")
	if !ok || !st.Available || st.Port != 17974 || st.Node == nil || st.Node.Protocol != "vless" {
		t.Fatalf("matched sub: %+v", st)
	}
	if _, ok := svc.Subscription("nope"); ok {
		t.Error("unmatched rule should not be published")
	}
	if len(svc.Subscriptions()) != 1 {
		t.Errorf("subs = %d", len(svc.Subscriptions()))
	}
	// Temporary removal; still-matching port re-adds on next refresh.
	if !svc.RemoveAutoPair("rv") {
		t.Fatal("remove failed")
	}
	svc.Refresh(context.Background(), true)
	if st, ok := svc.Subscription("rv"); !ok || !st.Available {
		t.Errorf("removed pair should be re-added: %+v", st)
	}
}
