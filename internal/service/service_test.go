package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"v2sub/internal/config"
)

// hotReloadFixture builds a service with an upstream that never changes and a
// single proxy config file. writeProxy replaces the proxy config atomically
// (as an editor or config generator would) and returns the resulting SNI.
type hotReloadFixture struct {
	dir   string
	proxy string
	out   string
	svc   *Service
	calls *int
}

func newHotReloadFixture(t *testing.T) *hotReloadFixture {
	t.Helper()
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "template.json")
	proxy := filepath.Join(dir, "xray.json")
	out := filepath.Join(dir, "out")
	if err := os.WriteFile(tmpl, []byte(`{"inbounds":[{"port":{PORT},"protocol":"vmess","settings":{"clients":[{"id":"x"}]}}],"outbounds":[{"protocol":"freedom"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeProxy(t, proxy, "sni-1.example")

	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`[{"key":"k1","name":"rv","enable":true,"targetPort":10443,"targetAddresses":["192.168.1.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:17974"}}]`))
	}))
	t.Cleanup(up.Close)
	cfg, err := config.Parse([]byte(`
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + out + `"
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
	return &hotReloadFixture{dir: dir, proxy: proxy, out: out, svc: svc, calls: &calls}
}

func writeProxy(t *testing.T, path, sni string) {
	t.Helper()
	content := fmt.Sprintf(`{"inbounds":[{"tag":"rv","port":10443,"protocol":"vless","settings":{"clients":[{"id":"u1"}]},"streamSettings":{"security":"reality","realitySettings":{"publicKey":"pk","shortId":"sid","serverNames":["%s"]}}}]}`, sni)
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func (f *hotReloadFixture) refreshedAt(t *testing.T) time.Time {
	t.Helper()
	f.svc.Refresh(context.Background(), false)
	at := f.svc.ConfigReloaded()
	if at.IsZero() {
		t.Fatal("config reload timestamp is zero")
	}
	return at
}

func subSNI(t *testing.T, svc *Service) string {
	t.Helper()
	st, ok := svc.Subscription("rv")
	if !ok || !st.Available || st.Node == nil {
		t.Fatalf("rv unavailable: %+v", st)
	}
	return st.Node.SNI
}

func TestConfigUnchangedDoesNotReload(t *testing.T) {
	f := newHotReloadFixture(t)
	if got := subSNI(t, f.svc); got != "sni-1.example" {
		t.Fatalf("initial sni = %q", got)
	}

	// No config change: multiple refreshes must not mark a reload or rewrite output.
	for i := 0; i < 2; i++ {
		f.svc.Refresh(context.Background(), false)
	}
	if !f.svc.ConfigReloaded().IsZero() {
		t.Fatalf("unexpected reload at %v", f.svc.ConfigReloaded())
	}
	if err := f.svc.ConfigReloadError(); err != "" {
		t.Fatalf("reload error = %q", err)
	}
	applied := f.svc.ApplyStatus().AppliedAt
	f.svc.Refresh(context.Background(), false)
	if got := f.svc.ApplyStatus().AppliedAt; got == nil || applied == nil || !got.Equal(*applied) {
		t.Fatalf("output rewritten without config change: %v -> %v", applied, got)
	}
	b, err := os.ReadFile(filepath.Join(f.out, "combined.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"port": 10443`) {
		t.Fatalf("combined.json: %s", b)
	}
}

func TestConfigChangeReloadsSNIAndParameters(t *testing.T) {
	f := newHotReloadFixture(t)
	f.svc.Refresh(context.Background(), false) // establish baseline
	if got := subSNI(t, f.svc); got != "sni-1.example" {
		t.Fatalf("initial sni = %q", got)
	}

	writeProxy(t, f.proxy, "sni-2.example")
	at := f.refreshedAt(t)
	if got := subSNI(t, f.svc); got != "sni-2.example" {
		t.Fatalf("sni after reload = %q", got)
	}
	st, _ := f.svc.Subscription("rv")
	if st.Node.Security != "reality" || st.Node.PublicKey != "pk" || st.Node.ShortID != "sid" {
		t.Fatalf("reality params lost: %+v", st.Node)
	}
	if !f.svc.Health().ConfigReloadedAt.Equal(at) {
		t.Fatalf("health reload time = %v, want %v", f.svc.Health().ConfigReloadedAt, at)
	}

	// Subsequent refresh without changes keeps the same timestamp.
	f.svc.Refresh(context.Background(), false)
	if !f.svc.ConfigReloaded().Equal(at) {
		t.Fatalf("reload time changed without config change: %v -> %v", at, f.svc.ConfigReloaded())
	}
}

func TestConfigDeleteAndRestoreReload(t *testing.T) {
	f := newHotReloadFixture(t)
	f.svc.Refresh(context.Background(), false)
	if got := subSNI(t, f.svc); got != "sni-1.example" {
		t.Fatalf("initial sni = %q", got)
	}
	first := f.svc.ConfigReloaded()

	if err := os.Remove(f.proxy); err != nil {
		t.Fatal(err)
	}
	f.svc.Refresh(context.Background(), false)
	if st, ok := f.svc.Subscription("rv"); !ok || st.Available {
		t.Fatalf("deleted config should make sub unavailable: %+v", st)
	}
	if !f.svc.ConfigReloaded().After(first) {
		t.Fatalf("delete did not advance reload time: %v", first)
	}
	if f.svc.ConfigReloadError() != "" {
		t.Fatalf("delete reported error: %q", f.svc.ConfigReloadError())
	}
	second := f.svc.ConfigReloaded()

	writeProxy(t, f.proxy, "sni-3.example")
	f.svc.Refresh(context.Background(), false)
	if got := subSNI(t, f.svc); got != "sni-3.example" {
		t.Fatalf("sni after restore = %q", got)
	}
	if !f.svc.ConfigReloaded().After(second) {
		t.Fatalf("restore did not advance reload time: %v", second)
	}
}

func TestRefreshTriggeredReloadPreservesOtherState(t *testing.T) {
	f := newHotReloadFixture(t)
	if !f.svc.RemoveAutoPair("rv") {
		t.Fatal("remove failed")
	}
	f.svc.Refresh(context.Background(), true) // re-adds because port still matches
	uuid := f.svc.SubUUID("rv")
	allUUID := f.svc.AllUUID()

	writeProxy(t, f.proxy, "sni-4.example")
	f.svc.Refresh(context.Background(), false) // non-forced, like the ticker
	if got := subSNI(t, f.svc); got != "sni-4.example" {
		t.Fatalf("sni = %q", got)
	}
	if f.svc.SubUUID("rv") != uuid || f.svc.AllUUID() != allUUID {
		t.Fatal("reload must not rotate UUIDs")
	}
	if st, ok := f.svc.Subscription("rv"); !ok || !st.Available {
		t.Fatalf("temporarily removed pair not restored: %+v", st)
	}
	if n := *f.calls; n == 0 {
		t.Fatal("upstream was never fetched")
	}
}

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
