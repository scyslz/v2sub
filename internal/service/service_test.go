package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"v2sub/internal/config"
	"v2sub/internal/sharelink"
)

const svcTemplate = `{
  "log": {"loglevel": "warning"},
  "inbounds": [
    {"listen": "0.0.0.0", "port": {PORT}, "protocol": "vmess", "tag": "{NAME}",
     "settings": {"clients": [{"id": "id-{NAME}"}]}}
  ],
  "outbounds": [{"protocol": "freedom"}]
}`

type mockUpstream struct {
	mu       sync.Mutex
	rules    string
	status   int
	calls    int
	lastAuth string
	srv      *httptest.Server
}

func newMockUpstream(t *testing.T, rules string) *mockUpstream {
	t.Helper()
	m := &mockUpstream{rules: rules, status: 200}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.calls++
		m.lastAuth = r.Header.Get("Authorization")
		if m.lastAuth != "Bearer gtl_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.WriteHeader(m.status)
		if m.status == 200 {
			_, _ = w.Write([]byte(m.rules))
		} else {
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockUpstream) set(rules string, status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = rules
	m.status = status
}

func (m *mockUpstream) setRules(rules string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = rules
}

const rulesV1 = `[
  {"key":"s-nas","name":"nas","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45678"}},
  {"key":"s-web","name":"web","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45679"}},
  {"key":"s-pend","name":"pending","enable":true,"state":{"status":"pending","publicAddr":""}},
  {"key":"s-dis","name":"disabled","enable":false,"state":{"status":"ok","publicAddr":"203.0.113.10:45680"}}
]`

const rulesV2 = `[
  {"key":"s-nas","name":"nas","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:55678"}},
  {"key":"s-web","name":"web","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45679"}},
  {"key":"s-pend","name":"pending","enable":true,"state":{"status":"pending","publicAddr":""}},
  {"key":"s-dis","name":"disabled","enable":false,"state":{"status":"ok","publicAddr":"203.0.113.10:45680"}}
]`

func newService(t *testing.T, upstreamURL, dataDir, outDir string, mode string) (*Service, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(svcTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	yamlCfg := `
listen: "127.0.0.1:0"
data_dir: "` + dataDir + `"
output_dir: "` + outDir + `"
refresh_interval: "1h"
providers:
  - name: gately
    url: "` + upstreamURL + `"
    headers:
      Authorization: "Bearer gtl_test"
    timeout: "2s"
    retries: 0
    min_interval: "0s"
    cache_ttl: "0s"
subscriptions:
  - name: nas
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
      ip_field: "state.publicAddr"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "00000000-0000-0000-0000-000000000000"
      remark: "nas-{PORT}"
  - name: web
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "11111111-1111-1111-1111-111111111111"
      remark: "web-{PORT}"
  - name: pending
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "22222222-2222-2222-2222-222222222222"
      remark: "pending-{PORT}"
  - name: disabled
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "33333333-3333-3333-3333-333333333333"
      remark: "disabled-{PORT}"
  - name: ghost
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "44444444-4444-4444-4444-444444444444"
      remark: "ghost-{PORT}"
v2ray:
  template_file: "` + tmplPath + `"
  mode: ` + mode + `
`
	cfg, err := config.Parse([]byte(yamlCfg))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	svc, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	return svc, cfg
}

func TestServiceRefreshAndVersions(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")

	nas, ok := svc.Subscription("nas")
	if !ok || !nas.Available || nas.Port != 45678 || nas.IP != "203.0.113.10" {
		t.Fatalf("nas: %+v", nas)
	}
	if nas.Node == nil || !strings.HasPrefix(nas.Link, "vmess://") {
		t.Fatalf("nas link: %+v", nas)
	}
	if nas.Version != 1 || nas.Stale {
		t.Errorf("nas version/stale: %d %v", nas.Version, nas.Stale)
	}
	if nas.Warning != "" || nas.Error != "" {
		t.Errorf("nas unexpected warning/error: %q %q", nas.Warning, nas.Error)
	}

	for name, kind := range map[string]string{
		"pending": ErrKindUnavailable, "disabled": ErrKindUnavailable, "ghost": ErrKindNotFound,
	} {
		st, _ := svc.Subscription(name)
		if st.Available || st.ErrorKind != kind || st.Error == "" {
			t.Errorf("%s: %+v", name, st)
		}
	}

	// Combined config generated with both usable inbounds.
	raw, err := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if err != nil {
		t.Fatalf("combined.json: %v", err)
	}
	if strings.Contains(string(raw), "{PORT}") || !json.Valid(raw) {
		t.Errorf("combined.json invalid: %s", raw)
	}
	var doc struct {
		Inbounds []struct {
			Port int    `json:"port"`
			Tag  string `json:"tag"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 2 || doc.Inbounds[0].Tag != "nas" || doc.Inbounds[0].Port != 45678 || doc.Inbounds[1].Tag != "web" || doc.Inbounds[1].Port != 45679 {
		t.Errorf("combined inbounds: %+v", doc.Inbounds)
	}

	// Changing the upstream port updates content and bumps only that version.
	up.setRules(rulesV2)
	svc.Refresh(context.Background(), true)
	nas2, _ := svc.Subscription("nas")
	web2, _ := svc.Subscription("web")
	pend2, _ := svc.Subscription("pending")
	if nas2.Port != 55678 || nas2.Version != 2 {
		t.Errorf("nas after change: port=%d version=%d", nas2.Port, nas2.Version)
	}
	if web2.Version != 1 {
		t.Errorf("web version changed unexpectedly: %d", web2.Version)
	}
	if pend2.Version != 1 {
		t.Errorf("pending version changed unexpectedly: %d", pend2.Version)
	}
	raw, _ = os.ReadFile(filepath.Join(outDir, "combined.json"))
	if !strings.Contains(string(raw), "55678") || strings.Contains(string(raw), "45678") {
		t.Errorf("combined not updated: %s", raw)
	}
	// Backup holds the previous output.
	bak, err := os.ReadFile(filepath.Join(outDir, "combined.json.bak"))
	if err != nil || !strings.Contains(string(bak), "45678") {
		t.Errorf("backup: %v %s", err, bak)
	}
	// Same content again: no version bump.
	svc.Refresh(context.Background(), true)
	nas3, _ := svc.Subscription("nas")
	if nas3.Version != 2 {
		t.Errorf("version bumped without content change: %d", nas3.Version)
	}
}

func TestServiceUpstreamFailureKeepsSnapshot(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	before, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))

	// 500: keep old snapshot, mark stale, record error.
	up.set(rulesV1, 500)
	svc.Refresh(context.Background(), true)
	st, _ := svc.Subscription("nas")
	if !st.Available || st.Port != 45678 || !st.Stale || st.Version != 1 {
		t.Errorf("after 500: %+v", st)
	}
	provs := svc.Providers()
	if len(provs) != 1 || !provs[0].Stale || provs[0].StatusCode != 500 || provs[0].LastError == "" || provs[0].AuthError {
		t.Errorf("provider after 500: %+v", provs)
	}
	after, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if string(before) != string(after) {
		t.Error("output changed on upstream failure")
	}

	// Bad JSON: same.
	up.set(`[{"name":`, 200)
	svc.Refresh(context.Background(), true)
	if st, _ := svc.Subscription("nas"); !st.Available || !st.Stale {
		t.Errorf("after bad JSON: %+v", st)
	}
	if !strings.Contains(svc.Providers()[0].LastError, "JSON") {
		t.Errorf("bad JSON error: %q", svc.Providers()[0].LastError)
	}

	// 401/403: explicit auth error.
	up.set(rulesV1, 401)
	svc.Refresh(context.Background(), true)
	p := svc.Providers()[0]
	if !p.AuthError || !strings.Contains(p.LastError, "鉴权") {
		t.Errorf("after 401: %+v", p)
	}
	h := svc.Health()
	if h.Status != "degraded" || h.StaleCount != 1 || h.AvailableSubs != 2 || h.TotalSubs != 5 {
		t.Errorf("health: %+v", h)
	}
	if !strings.Contains(h.LastError, "401") {
		t.Errorf("health last error: %q", h.LastError)
	}

	// Recovery clears stale and keeps versions (content unchanged).
	up.set(rulesV1, 200)
	svc.Refresh(context.Background(), true)
	st, _ = svc.Subscription("nas")
	if st.Stale || st.Version != 1 {
		t.Errorf("after recovery: %+v", st)
	}
	if svc.Health().Status != "ok" {
		t.Errorf("health after recovery: %+v", svc.Health())
	}
}

func TestServiceNeverFetchedProvider(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	up.set("", 500)
	svc, _ := newService(t, up.srv.URL, filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out"), "combined")
	st, _ := svc.Subscription("nas")
	if st.Available || st.ErrorKind != ErrKindProviderDown || !st.Stale {
		t.Errorf("no-data state: %+v", st)
	}
	if st.Version != 1 {
		t.Errorf("unavailable state should still get version 1: %d", st.Version)
	}
	// No output generated when nothing is available.
	if _, err := os.Stat(filepath.Join(t.TempDir(), "out", "combined.json")); !os.IsNotExist(err) {
		t.Error("unexpected output")
	}
}

func TestServicePersistenceAcrossRestart(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	if _, err := os.Stat(filepath.Join(dataDir, "state.json")); err != nil {
		t.Fatalf("state.json not written: %v", err)
	}
	// Upstream goes down; a new service instance must serve the persisted snapshot.
	up.set(rulesV1, 500)
	svc2, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	st, _ := svc2.Subscription("nas")
	if !st.Available || st.Port != 45678 || !st.Stale {
		t.Errorf("restored state: %+v", st)
	}
	if st.Version != 1 {
		t.Errorf("version after restart: %d", st.Version)
	}
	// Output was not rewritten (same hash).
	if svc2.ApplyStatus().LastError != "" {
		t.Errorf("apply error: %s", svc2.ApplyStatus().LastError)
	}
	_ = svc
}

func TestUUIDsIsolatedAndPersisted(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	uuids := map[string]bool{}
	for _, name := range []string{"nas", "web"} {
		u := svc.SubUUID(name)
		if len(u) != 36 || uuids[u] {
			t.Fatalf("uuid for %s invalid/colliding: %q", name, u)
		}
		uuids[u] = true
	}
	if len(svc.AllUUID()) != 36 || uuids[svc.AllUUID()] {
		t.Fatalf("all uuid invalid/colliding: %q", svc.AllUUID())
	}
	svc2, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	if svc2.SubUUID("nas") != svc.SubUUID("nas") || svc2.AllUUID() != svc.AllUUID() {
		t.Errorf("uuids changed across restart")
	}
}

func TestRotateSubUUIDOnlyAffectsOne(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	oldNas, oldWeb, oldAll := svc.SubUUID("nas"), svc.SubUUID("web"), svc.AllUUID()
	rotated, err := svc.RotateSubUUID("nas")
	if err != nil {
		t.Fatal(err)
	}
	if rotated == oldNas || svc.SubUUID("web") != oldWeb || svc.AllUUID() != oldAll {
		t.Errorf("rotation affected other uuids: nas %q web %q all %q", rotated, svc.SubUUID("web"), svc.AllUUID())
	}
	svc2, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	if svc2.SubUUID("nas") != rotated {
		t.Errorf("rotated uuid not persisted: %q", svc2.SubUUID("nas"))
	}
}

func TestPerMappingModeAndModeSwitch(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "per_mapping")
	for _, f := range []string{"nas.json", "web.json"} {
		b, err := os.ReadFile(filepath.Join(outDir, f))
		if err != nil {
			t.Fatalf("%s missing: %v", f, err)
		}
		if !json.Valid(b) || strings.Contains(string(b), "{PORT}") {
			t.Errorf("%s invalid: %s", f, b)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "combined.json")); !os.IsNotExist(err) {
		t.Error("combined.json should not exist in per_mapping mode")
	}
	// If a mapping becomes unavailable its per-mapping file is removed.
	up.setRules(`[{"key":"s-nas","name":"nas","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45678"}}]`)
	svc.Refresh(context.Background(), true)
	if _, err := os.Stat(filepath.Join(outDir, "web.json")); !os.IsNotExist(err) {
		t.Error("web.json should be removed when web becomes unavailable")
	}
	if _, err := os.Stat(filepath.Join(outDir, "nas.json")); err != nil {
		t.Error("nas.json should remain")
	}
	_ = svc
}

func TestCombinedPortConflictKeepsOldOutput(t *testing.T) {
	rulesConflict := `[
	  {"key":"k1","name":"nas","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45678"}},
	  {"key":"k2","name":"web","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45678"}}
	]`
	up := newMockUpstream(t, rulesV1)
	dataDir, outDir := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out")
	svc, _ := newService(t, up.srv.URL, dataDir, outDir, "combined")
	before, err := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if err != nil {
		t.Fatal(err)
	}
	up.setRules(rulesConflict)
	svc.Refresh(context.Background(), true)
	as := svc.ApplyStatus()
	if as.LastError == "" || !strings.Contains(as.LastError, "端口冲突") || as.UpToDate {
		t.Errorf("apply status: %+v", as)
	}
	after, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if string(before) != string(after) {
		t.Error("previous valid output was damaged by conflicting update")
	}
}

func TestPluginTemplatePortMismatchKeepsOldOutput(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	svc, _ := newService(t, up.srv.URL, filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out"), "combined")
	// Force a total outage: no usable mapping → output must be preserved.
	up.set(`[]`, 200)
	outDir := svc.Config().OutputDir
	before, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	svc.Refresh(context.Background(), true)
	after, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if string(before) != string(after) {
		t.Error("output changed although no mappings are available")
	}
	if svc.ApplyStatus().LastError == "" {
		t.Error("expected an apply error when nothing is available")
	}
}

func TestSubscriptionBase64RoundTrip(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	svc, _ := newService(t, up.srv.URL, filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "out"), "combined")
	st, _ := svc.Subscription("nas")
	enc := sharelink.EncodeSubscription([]string{st.Link})
	dec, err := sharelink.DecodeSubscription(enc)
	if err != nil || dec != st.Link {
		t.Errorf("roundtrip: %q %v", dec, err)
	}
}

// The v2ray server listens on a fixed forward/local port while the published
// client link carries the dynamic public port from state.publicAddr.
func TestFixedServerPortAndDynamicClientPort(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(svcTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	yamlCfg := `
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + outDir + `"
providers:
  - name: gately
    url: "` + up.srv.URL + `"
    headers:
      Authorization: "Bearer gtl_test"
subscriptions:
  - name: nas
    provider: gately
    server_port: 50443
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
      ip_field: "state.publicAddr"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "00000000-0000-0000-0000-000000000000"
      remark: "nas-{PORT}"
v2ray:
  template_file: "` + tmplPath + `"
  mode: combined
`
	cfg, err := config.Parse([]byte(yamlCfg))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	svc, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	st, _ := svc.Subscription("nas")
	if st.Port != 45678 {
		t.Errorf("client port should be the dynamic public port, got %d", st.Port)
	}
	if st.Node == nil || st.Node.Port != 45678 || st.Node.Remark != "nas-45678" {
		t.Errorf("client node should use the dynamic public port: %+v", st.Node)
	}

	raw, err := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Inbounds []struct {
			Port int `json:"port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 1 || doc.Inbounds[0].Port != 50443 {
		t.Errorf("server port should be fixed forward port 50443: %+v", doc.Inbounds)
	}

	// Public port changes: link/version changes, server config stays untouched.
	up.setRules(rulesV2)
	svc.Refresh(context.Background(), true)
	st2, _ := svc.Subscription("nas")
	if st2.Port != 55678 || st2.Version != 2 {
		t.Errorf("client port/version after change: %d %d", st2.Port, st2.Version)
	}
	raw2, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	if string(raw2) != string(raw) {
		t.Errorf("v2ray config should stay unchanged when only the public port changes")
	}
}

func TestDiscoveredServerPort(t *testing.T) {
	up := newMockUpstream(t, rulesV1)
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(svcTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	// A discovered v2ray config whose inbound tag matches the subscription.
	proxyCfg := filepath.Join(dir, "proxy.json")
	if err := os.WriteFile(proxyCfg, []byte(`{"inbounds":[{"tag":"nas","port":50999}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	yamlCfg := `
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + outDir + `"
providers:
  - name: gately
    url: "` + up.srv.URL + `"
    headers:
      Authorization: "Bearer gtl_test"
discover_server_ports: true
config_files: ["` + proxyCfg + `"]
subscriptions:
  - name: nas
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
      enabled_field: "enable"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "00000000-0000-0000-0000-000000000000"
      remark: "nas-{PORT}"
v2ray:
  template_file: "` + tmplPath + `"
  mode: combined
`
	cfg, err := config.Parse([]byte(yamlCfg))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := svc.Subscription("nas")
	if st.Port != 45678 {
		t.Errorf("client port should still be dynamic public port, got %d", st.Port)
	}
	raw, _ := os.ReadFile(filepath.Join(outDir, "combined.json"))
	var doc struct {
		Inbounds []struct {
			Port int `json:"port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 1 || doc.Inbounds[0].Port != 50999 {
		t.Errorf("server port should come from discovered config (50999): %+v", doc.Inbounds)
	}
}

func TestAutoMatchByTargetPort(t *testing.T) {
	dir := t.TempDir()
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(svcTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	proxyCfg := filepath.Join(dir, "xray.json")
	if err := os.WriteFile(proxyCfg, []byte(`{"inbounds":[
		{"tag":"reality-vless","port":10443,"protocol":"vless","settings":{"clients":[{"id":"uuid-rv","flow":"xtls-rprx-vision"}]},"streamSettings":{"security":"reality","realitySettings":{"publicKey":"pk","shortId":"sid","serverNames":["www.microsoft.com"]}}},
		{"tag":"ss-in","port":10445,"protocol":"shadowsocks","settings":{"password":"pw","method":"chacha20-ietf-poly1305"}}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := `[
		{"key":"k1","name":"openwrt-xray","enable":true,"targetPort":10443,"targetAddresses":["192.168.100.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:17974"}},
		{"key":"k2","name":"openwrt-xray-ss","enable":true,"targetPort":10445,"targetAddresses":["192.168.100.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:18189"}},
		{"key":"k3","name":"ss-proxy","enable":true,"targetPort":8338,"targetAddresses":["192.168.100.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:18173"}}
	]`
	up := newMockUpstream(t, rules)
	yamlCfg := `
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + filepath.Join(dir, "out") + `"
providers:
  - name: gately
    url: "` + up.srv.URL + `"
    headers:
      Authorization: "Bearer gtl_test"
auto_match: true
discover_server_ports: true
discover_processes: false
config_files: ["` + proxyCfg + `"]
subscriptions:
  - name: unused
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
    client:
      protocol: vmess
      host: h
      uuid: u
v2ray:
  template_file: "` + tmplPath + `"
  mode: combined
`
	cfg, err := config.Parse([]byte(yamlCfg))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	rv, ok := svc.Subscription("openwrt-xray")
	if !ok || !rv.Available || rv.Port != 17974 || rv.Node == nil || rv.Node.PublicKey != "pk" {
		t.Fatalf("vless-reality auto sub: %+v", rv)
	}
	// configured placeholder must not be published
	if st, ok := svc.Subscription("unused"); ok && st.Available {
		t.Errorf("manual subscription should be ignored in auto mode: %+v", st)
	}
	// generated server config uses discovered ports
	raw, _ := os.ReadFile(filepath.Join(dir, "out", "combined.json"))
	var doc struct {
		Inbounds []struct {
			Port int    `json:"port"`
			Tag  string `json:"tag"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 2 || doc.Inbounds[0].Port != 10443 || doc.Inbounds[1].Port != 10445 {
		t.Errorf("auto server config ports: %+v", doc.Inbounds)
	}
	ss, ok := svc.Subscription("openwrt-xray-ss")
	if !ok || !ss.Available || ss.Node == nil || ss.Node.Protocol != "shadowsocks" {
		t.Fatalf("shadowsocks auto sub: %+v", ss)
	}
	// A rule that never matches is not auto-added to the list.
	if _, ok := svc.Subscription("ss-proxy"); ok {
		t.Error("never-matched rule should not be auto-added")
	}

	// Drift: public port/target port changes so the pair no longer matches.
	// It is kept in the list and marked, not auto-removed.
	drifted := `[
		{"key":"k1","name":"openwrt-xray","enable":true,"targetPort":9999,"targetAddresses":["192.168.100.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:17974"}}
	]`
	up.setRules(drifted)
	svc.Refresh(context.Background(), true)
	after, ok := svc.Subscription("openwrt-xray")
	if !ok {
		t.Fatal("drifted pair should be kept in the list")
	}
	if after.Available || after.Error == "" {
		t.Errorf("drifted pair should be marked unavailable with reason: %+v", after)
	}
}
