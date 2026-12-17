package httpserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"v2sub/internal/config"
	"v2sub/internal/service"
)

const testTemplate = `{
  "log": {"loglevel": "warning"},
  "inbounds": [
    {
      "listen": "0.0.0.0",
      "port": {PORT},
      "protocol": "vmess",
      "settings": {"clients": [{"id": "00000000-0000-0000-0000-000000000000"}]},
      "tag": "{NAME}"
    }
  ],
  "outbounds": [{"protocol": "freedom"}]
}`

const testGatelyRules = `[
  {
    "key": "s-abc123",
    "name": "nas",
    "enable": true,
    "protocol": "tcp",
    "localPort": 50443,
    "state": {"status": "ok", "publicAddr": "203.0.113.10:45678"}
  },
  {
    "key": "s-down",
    "name": "down",
    "enable": true,
    "protocol": "tcp",
    "localPort": 50444,
    "state": {"status": "pending", "publicAddr": ""}
  },
  {
    "key": "s-web",
    "name": "web",
    "enable": true,
    "protocol": "tcp",
    "localPort": 50445,
    "state": {"status": "ok", "publicAddr": "203.0.113.10:45679"}
  }
]`

// newTestServer starts a mock Gately upstream and a real v2sub service/server
// wired to it, returning the v2sub base URL.
func newTestServer(t *testing.T, token string) (*httptest.Server, *service.Service) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/stun/rules" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer gtl_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testGatelyRules))
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(testTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + filepath.Join(dir, "out") + `"
refresh_interval: "1h"
token: "` + token + `"
providers:
  - name: gately
    url: "` + upstream.URL + `/api/stun/rules"
    headers:
      Authorization: "Bearer gtl_test"
    timeout: "5s"
    retries: 0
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
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "11111111-1111-1111-1111-111111111111"
      remark: "web-{PORT}"
  - name: down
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
      uuid: "22222222-2222-2222-2222-222222222222"
      remark: "down-{PORT}"
v2ray:
  template_file: "` + tmplPath + `"
  mode: combined
`
	cfg, err := config.Parse([]byte(cfgYAML))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	svc, err := service.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	srv := httptest.NewServer(New(svc, nil).Handler())
	t.Cleanup(srv.Close)
	return srv, svc
}

// TestCustomPrefixesAndPublicConfig verifies that route prefixes are
// configurable and exposed to the static panel via /_config.
func TestCustomPrefixesAndPublicConfig(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(testGatelyRules))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	tmplPath := filepath.Join(dir, "template.json")
	if err := os.WriteFile(tmplPath, []byte(testTemplate), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + filepath.Join(dir, "out") + `"
admin_prefix: "/manage"
sub_prefix: "/s"
providers:
  - name: gately
    url: "` + upstream.URL + `/api/stun/rules"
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
	cfg, err := config.Parse([]byte(cfgYAML))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(svc, nil).Handler())
	defer srv.Close()

	_, body := doReq(t, http.MethodGet, srv.URL+"/_config", "", nil)
	var c map[string]any
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	if c["admin_prefix"] != "/manage" || c["sub_prefix"] != "/s" {
		t.Errorf("_config: %v", c)
	}
	res, _ := doReq(t, http.MethodGet, srv.URL+"/manage/v1/subscriptions", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("custom admin path status = %d", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	if res.StatusCode == http.StatusOK {
		t.Errorf("old admin path should be gone, got %d", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/s/nas", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("custom sub path status = %d", res.StatusCode)
	}
}

func doReq(t *testing.T, method, url, token string, body io.Reader) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(b)
}

func TestWebUIIndexAndAssets(t *testing.T) {
	srv, _ := newTestServer(t, "")

	res, body := doReq(t, http.MethodGet, srv.URL+"/", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q, want text/html", ct)
	}
	for _, want := range []string{"v2sub 订阅面板", "/style.css", "/app.js", "订阅", "查看全部", "状态"} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html 缺少 %q", want)
		}
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("缺少 nosniff 安全头")
	}

	for _, asset := range []struct{ path, ctype string }{
		{"/style.css", "text/css"},
		{"/app.js", "javascript"},
	} {
		res, body := doReq(t, http.MethodGet, srv.URL+asset.path, "", nil)
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d", asset.path, res.StatusCode)
		}
		if !strings.Contains(res.Header.Get("Content-Type"), asset.ctype) {
			t.Errorf("GET %s Content-Type = %q, want containing %q", asset.path, res.Header.Get("Content-Type"), asset.ctype)
		}
		if len(body) == 0 {
			t.Errorf("GET %s returned empty body", asset.path)
		}
	}

	// The dashboard must not shadow API or subscription routes.
	res, _ = doReq(t, http.MethodGet, srv.URL+"/healthz", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /healthz status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/nas", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /sub/nas status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/all", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /sub/all status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /api/v1/subscriptions status = %d, want 200", res.StatusCode)
	}
}

func TestWebUIDashboardBackingAPIs(t *testing.T) {
	srv, _ := newTestServer(t, "")

	// 1. Subscription list metadata used to render the table.
	res, body := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("subscriptions status = %d", res.StatusCode)
	}
	var subs []map[string]any
	if err := json.Unmarshal([]byte(body), &subs); err != nil {
		t.Fatalf("decode subscriptions: %v", err)
	}
	if len(subs) != 3 {
		t.Fatalf("got %d subscriptions, want 3", len(subs))
	}
	byName := map[string]map[string]any{}
	for _, s := range subs {
		byName[s["name"].(string)] = s
	}
	if byName["nas"]["available"] != true || byName["nas"]["port"].(float64) != 45678 {
		t.Errorf("nas metadata = %v, want available with port 45678", byName["nas"])
	}
	if byName["down"]["available"] != false || byName["down"]["error"] == nil {
		t.Errorf("down metadata = %v, want unavailable with error reason", byName["down"])
	}

	// 2. Single subscription: base64 text (default) and JSON.
	res, body = doReq(t, http.MethodGet, srv.URL+"/sub/nas", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/sub/nas status = %d", res.StatusCode)
	}
	if strings.TrimSpace(body) == "" || strings.HasPrefix(strings.TrimSpace(body), "{") {
		t.Errorf("/sub/nas should return base64 text, got %q", body)
	}
	res, body = doReq(t, http.MethodGet, srv.URL+"/sub/nas?format=json", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/sub/nas?format=json status = %d", res.StatusCode)
	}
	var one map[string]any
	if err := json.Unmarshal([]byte(body), &one); err != nil {
		t.Fatalf("decode /sub/nas?format=json: %v (%s)", err, body)
	}
	if one["port"].(float64) != 45678 || one["link"] == "" {
		t.Errorf("single subscription JSON unexpected: %v", one)
	}
	// Unavailable subscription surfaced as 503 with reason.
	res, body = doReq(t, http.MethodGet, srv.URL+"/sub/down", "", nil)
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("/sub/down status = %d, want 503", res.StatusCode)
	}
	if !strings.Contains(body, `"reason"`) {
		t.Errorf("/sub/down body should include reason: %s", body)
	}

	// 3. All subscriptions: base64 text and JSON array of only available ones.
	res, body = doReq(t, http.MethodGet, srv.URL+"/sub/all", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/sub/all status = %d", res.StatusCode)
	}
	res, body = doReq(t, http.MethodGet, srv.URL+"/sub/all?format=json", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/sub/all?format=json status = %d", res.StatusCode)
	}
	var all []map[string]any
	if err := json.Unmarshal([]byte(body), &all); err != nil {
		t.Fatalf("decode /sub/all?format=json: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("/sub/all JSON has %d items, want 2 available", len(all))
	}

	// 4. Provider status and health for the status cards.
	res, body = doReq(t, http.MethodGet, srv.URL+"/api/v1/providers", "", nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"gately"`) {
		t.Errorf("/api/v1/providers status=%d body=%s", res.StatusCode, body)
	}
	res, body = doReq(t, http.MethodGet, srv.URL+"/healthz", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("/healthz status = %d", res.StatusCode)
	}
	var health map[string]any
	if err := json.Unmarshal([]byte(body), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health["v2ray"] == nil {
		t.Errorf("/healthz should expose v2ray apply status for the UI: %v", health)
	}
}

func TestWebUIWithToken(t *testing.T) {
	srv, _ := newTestServer(t, "s3cret")

	// The static dashboard itself is public; data calls require the token.
	res, _ := doReq(t, http.MethodGet, srv.URL+"/", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET / with token configured status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("subscriptions without token status = %d, want 401", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "s3cret", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("subscriptions with token status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/nas?token=s3cret", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("/sub/nas?token= status = %d, want 200", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodPost, srv.URL+"/api/v1/refresh", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("refresh without token status = %d, want 401", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodPost, srv.URL+"/api/v1/refresh", "s3cret", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("refresh with token status = %d, want 200", res.StatusCode)
	}
}

// TestWebUIPollingDoesNotMutateState ensures the read-only dashboard endpoints
// (the ones app.js polls) never change subscription versions.
func TestWebUIPollingReadOnly(t *testing.T) {
	srv, _ := newTestServer(t, "")
	_, before := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, p := range []string{"/", "/app.js", "/api/v1/subscriptions", "/api/v1/providers", "/healthz", "/sub/all?format=json"} {
				res, _ := doReq(t, http.MethodGet, srv.URL+p, "", nil)
				if res.StatusCode != http.StatusOK {
					t.Errorf("GET %s status = %d", p, res.StatusCode)
				}
			}
		}()
	}
	wg.Wait()
	_, after := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	if before != after {
		t.Errorf("read-only dashboard calls changed subscription state\nbefore=%s\nafter=%s", before, after)
	}
}

func TestUUIDSubscriptionPathsIsolated(t *testing.T) {
	srv, _ := newTestServer(t, "")
	_, body := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "", nil)
	var subs []map[string]any
	if err := json.Unmarshal([]byte(body), &subs); err != nil {
		t.Fatal(err)
	}
	uuidBy := map[string]string{}
	for _, s := range subs {
		uuidBy[s["name"].(string)] = s["uuid"].(string)
	}
	allUUID, _ := subs[0]["all_uuid"].(string)
	if len(uuidBy["nas"]) != 36 || len(uuidBy["web"]) != 36 || len(allUUID) != 36 {
		t.Fatalf("uuids: %v / all %q", uuidBy, allUUID)
	}
	// Each subscription reachable only with its own UUID.
	for _, name := range []string{"nas", "web"} {
		res, _ := doReq(t, http.MethodGet, srv.URL+"/sub/"+uuidBy[name]+"/"+name, "", nil)
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET own %s status = %d", name, res.StatusCode)
		}
	}
	res, _ := doReq(t, http.MethodGet, srv.URL+"/sub/"+uuidBy["web"]+"/nas", "", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("web uuid used for nas status = %d, want 404", res.StatusCode)
	}
	// All-link UUID works both as /sub/<uuid> and /sub/<uuid>/all.
	for _, p := range []string{"/sub/" + allUUID, "/sub/" + allUUID + "/all"} {
		res, _ := doReq(t, http.MethodGet, srv.URL+p, "", nil)
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d", p, res.StatusCode)
		}
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/00000000-0000-4000-8000-000000000000/nas", "", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("wrong uuid status = %d, want 404", res.StatusCode)
	}
	// Legacy path keeps working for existing clients.
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/nas", "", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("legacy path status = %d", res.StatusCode)
	}
}

func TestRotateUUIDEndpoint(t *testing.T) {
	srv, _ := newTestServer(t, "s3cret")
	_, meta := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "s3cret", nil)
	var subs []map[string]any
	if err := json.Unmarshal([]byte(meta), &subs); err != nil {
		t.Fatal(err)
	}
	old, _ := subs[0]["uuid"].(string)

	res, _ := doReq(t, http.MethodPost, srv.URL+"/api/v1/uuid/rotate", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without token status = %d, want 401", res.StatusCode)
	}

	rotated, body := doReq(t, http.MethodPost, srv.URL+"/api/v1/uuid/rotate", "s3cret", nil)
	if rotated.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rotated.StatusCode, body)
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["uuid"] == "" || out["uuid"] == old {
		t.Errorf("uuid not rotated: %q -> %q", old, out["uuid"])
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/"+old+"/nas", "s3cret", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("old uuid path status = %d, want 404", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/"+out["all_uuid"]+"", "s3cret", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("new all uuid path status = %d", res.StatusCode)
	}
}

func TestRotateSingleSubUUIDEndpoint(t *testing.T) {
	srv, _ := newTestServer(t, "s3cret")
	_, meta := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "s3cret", nil)
	var subs []map[string]any
	if err := json.Unmarshal([]byte(meta), &subs); err != nil {
		t.Fatal(err)
	}
	oldNas, oldWeb := subs[0]["uuid"].(string), subs[1]["uuid"].(string)

	res, _ := doReq(t, http.MethodPost, srv.URL+"/api/v1/uuid/rotate/nas", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without token status = %d, want 401", res.StatusCode)
	}

	_, body := doReq(t, http.MethodPost, srv.URL+"/api/v1/uuid/rotate/nas", "s3cret", nil)
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["uuid"] == "" || out["uuid"] == oldNas {
		t.Errorf("nas uuid not rotated: %q -> %q", oldNas, out["uuid"])
	}
	_, meta2 := doReq(t, http.MethodGet, srv.URL+"/api/v1/subscriptions", "s3cret", nil)
	var subs2 []map[string]any
	_ = json.Unmarshal([]byte(meta2), &subs2)
	if subs2[1]["uuid"] != oldWeb {
		t.Errorf("web uuid changed unexpectedly: %q -> %q", oldWeb, subs2[1]["uuid"])
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/"+oldNas+"/nas", "s3cret", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("old nas uuid status = %d, want 404", res.StatusCode)
	}
	res, _ = doReq(t, http.MethodGet, srv.URL+"/sub/"+out["uuid"]+"/nas", "s3cret", nil)
	if res.StatusCode != http.StatusOK {
		t.Errorf("new nas uuid status = %d", res.StatusCode)
	}
}

func TestQRCodeEndpoint(t *testing.T) {
	srv, _ := newTestServer(t, "")

	url := srv.URL + "/qr?text=" + url.QueryEscape("http://127.0.0.1/sub/nas?token=s3cret")
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("content-type = %q", ct)
	}
	if len(body) < 8 || string(body[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Errorf("not a PNG: %x", body[:min(len(body), 8)])
	}

	res2, _ := doReq(t, http.MethodGet, srv.URL+"/qr", "", nil)
	if res2.StatusCode != http.StatusBadRequest {
		t.Errorf("missing text status = %d, want 400", res2.StatusCode)
	}
}
