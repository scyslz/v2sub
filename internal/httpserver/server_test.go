package httpserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"v2sub/internal/config"
	"v2sub/internal/service"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"key":"k1","name":"rv","enable":true,"targetPort":10443,"targetAddresses":["192.168.1.1"],"state":{"status":"ok","publicAddr":"1.2.3.4:17974"}}]`))
	}))
	t.Cleanup(up.Close)
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "template.json")
	proxy := filepath.Join(dir, "xray.json")
	_ = os.WriteFile(tmpl, []byte(`{"inbounds":[{"port":{PORT},"protocol":"vmess","settings":{"clients":[{"id":"x"}]}}],"outbounds":[{"protocol":"freedom"}]}`), 0600)
	_ = os.WriteFile(proxy, []byte(`{"inbounds":[{"tag":"rv","port":10443,"protocol":"vless","settings":{"clients":[{"id":"u1"}]}}]}`), 0600)
	cfg, err := config.Parse([]byte(`
listen: "127.0.0.1:0"
data_dir: "` + filepath.Join(dir, "data") + `"
output_dir: "` + filepath.Join(dir, "out") + `"
token: "s3cret"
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
	svc, err := service.New(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(svc, nil).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, url, token string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(body)
}

func TestEndpoints(t *testing.T) {
	srv := newServer(t)
	for _, p := range []string{"/healthz", "/_config"} {
		res, _ := do(t, "GET", srv.URL+p, "")
		if res.StatusCode != 200 {
			t.Errorf("GET %s = %d", p, res.StatusCode)
		}
	}
	res, _ := do(t, "GET", srv.URL+"/sub/rv", "s3cret")
	if res.StatusCode != 200 {
		t.Errorf("GET /sub/rv = %d", res.StatusCode)
	}
	res, body := do(t, "GET", srv.URL+"/api/v1/subscriptions", "")
	if res.StatusCode != 401 {
		t.Errorf("no token = %d", res.StatusCode)
	}
	res, body = do(t, "GET", srv.URL+"/api/v1/subscriptions", "s3cret")
	if res.StatusCode != 200 || !strings.Contains(body, `"name":"rv"`) {
		t.Errorf("authed subs = %d %s", res.StatusCode, body)
	}
	var subs []map[string]any
	_ = json.Unmarshal([]byte(body), &subs)
	uuid := subs[0]["uuid"].(string)
	res, _ = do(t, "GET", srv.URL+"/sub/"+uuid+"/rv", "s3cret")
	if res.StatusCode != 200 {
		t.Errorf("uuid path = %d", res.StatusCode)
	}
	res, body = do(t, "GET", srv.URL+"/api/v1/automatch", "s3cret")
	if !strings.Contains(body, `"matched":true`) {
		t.Errorf("automatch: %s", body)
	}
	res, _ = do(t, "GET", srv.URL+"/qr?text=hello", "")
	if res.StatusCode != 200 {
		t.Errorf("qr = %d", res.StatusCode)
	}
}
