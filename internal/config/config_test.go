package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

const sampleYAML = `
listen: "127.0.0.1:8080"
data_dir: "./data"
output_dir: "./out"
refresh_interval: "1m"
token: "${TEST_SUB_TOKEN}"
providers:
  - name: gately
    url: "http://192.168.1.2:16680/api/stun/rules"
    headers:
      Authorization: "Bearer ${TEST_GATELY_TOKEN}"
      Accept: "application/json"
    timeout: "10s"
    retries: 2
    min_interval: "5s"
    cache_ttl: "30s"
subscriptions:
  - name: nas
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
      uuid: "00000000-0000-0000-0000-000000000000"
      remark: "nas-{PORT}"
v2ray:
  template_file: "./template.json"
  mode: combined
`

func TestParseValidAndExpandEnv(t *testing.T) {
	t.Setenv("TEST_SUB_TOKEN", "sub-secret")
	t.Setenv("TEST_GATELY_TOKEN", "gtl_abc")
	cfg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if cfg.Token != "sub-secret" {
		t.Errorf("token not expanded: %q", cfg.Token)
	}
	if got := cfg.Providers[0].Headers["Authorization"]; got != "Bearer gtl_abc" {
		t.Errorf("authorization header: %q", got)
	}
	if cfg.Providers[0].Timeout.Duration != 10*time.Second {
		t.Errorf("timeout: %v", cfg.Providers[0].Timeout)
	}
	if cfg.RefreshInterval.Duration != time.Minute {
		t.Errorf("refresh: %v", cfg.RefreshInterval)
	}
	if cfg.Format != "base64" || cfg.V2Ray.Mode != "combined" {
		t.Errorf("defaults wrong: %+v %+v", cfg.Format, cfg.V2Ray)
	}
}

func TestParseServerPort(t *testing.T) {
	y := strings.Replace(sampleYAML, "    provider: gately", "    provider: gately\n    server_port: 50443", 1)
	t.Setenv("TEST_SUB_TOKEN", "sub-secret")
	t.Setenv("TEST_GATELY_TOKEN", "gtl_abc")
	cfg, err := Parse([]byte(y))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.Subscriptions[0].ServerPort != 50443 {
		t.Errorf("server_port: %d", cfg.Subscriptions[0].ServerPort)
	}
	bad := strings.Replace(y, "server_port: 50443", "server_port: 70000", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error for out-of-range server_port")
	}
}

func TestRoutePrefixes(t *testing.T) {
	t.Setenv("TEST_SUB_TOKEN", "sub-secret")
	t.Setenv("TEST_GATELY_TOKEN", "gtl_abc")
	cfg, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminPrefix != "/api" || cfg.SubPrefix != "/sub" {
		t.Errorf("defaults: admin=%q sub=%q", cfg.AdminPrefix, cfg.SubPrefix)
	}
	custom := strings.Replace(sampleYAML, "refresh_interval: \"1m\"", "refresh_interval: \"1m\"\nadmin_prefix: admin/api\nsub_prefix: /s/", 1)
	cfg2, err := Parse([]byte(custom))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.AdminPrefix != "/admin/api" || cfg2.SubPrefix != "/s" {
		t.Errorf("normalized: admin=%q sub=%q", cfg2.AdminPrefix, cfg2.SubPrefix)
	}
	bad := strings.Replace(sampleYAML, "refresh_interval: \"1m\"", "refresh_interval: \"1m\"\nadmin_prefix: /api\nsub_prefix: /api", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error when prefixes collide")
	}
}

func TestAutoMatchAllowsNoSubscriptions(t *testing.T) {
	t.Setenv("TEST_SUB_TOKEN", "sub-secret")
	t.Setenv("TEST_GATELY_TOKEN", "gtl_abc")
	y := sampleYAML
	// strip the subscriptions block
	start := strings.Index(y, "subscriptions:")
	end := strings.Index(y, "v2ray:")
	y = y[:start] + y[end:]
	y = strings.Replace(y, "refresh_interval: \"1m\"", "refresh_interval: \"1m\"\nauto_match: true", 1)
	if _, err := Parse([]byte(y)); err != nil {
		t.Fatalf("auto_match should allow zero subscriptions: %v", err)
	}
	if _, err := Parse([]byte(strings.Replace(y, "auto_match: true", "auto_match: false", 1))); err == nil {
		t.Fatal("non-auto mode requires at least one subscription")
	}
}

func TestParseMissingEnvFails(t *testing.T) {
	os.Unsetenv("TEST_SUB_TOKEN")
	os.Unsetenv("TEST_GATELY_TOKEN")
	if _, err := Parse([]byte(sampleYAML)); err == nil {
		t.Fatal("expected error for missing env vars")
	}
}

func TestValidationErrors(t *testing.T) {
	base := func() string {
		return strings.NewReplacer("${TEST_SUB_TOKEN}", "", "${TEST_GATELY_TOKEN}", "gtl_x").Replace(sampleYAML)
	}
	cases := map[string]struct {
		mut  func(string) string
		want string
	}{
		"unknown field":     {func(s string) string { return s + "\nbogus_field: 1\n" }, "解析配置"},
		"bad name":          {func(s string) string { return strings.Replace(s, "- name: nas", "- name: \"bad name\"", 1) }, "name"},
		"name all reserved": {func(s string) string { return strings.Replace(s, "- name: nas", "- name: all", 1) }, "保留字"},
		"dup name": {func(s string) string {
			second := `  - name: nas
    provider: gately
    port:
      path: "ports.{name}"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "00000000-0000-0000-0000-000000000001"
`
			return strings.Replace(s, "v2ray:\n", second+"v2ray:\n", 1)
		}, "重复"},
		"missing provider": {func(s string) string { return strings.Replace(s, "provider: gately", "provider: nope", 1) }, "不存在的 provider"},
		"dup provider": {func(s string) string {
			return strings.Replace(s, "subscriptions:", "  - name: gately\n    url: http://x/\nsubscriptions:", 1)
		}, "provider 名称重复"},
		"bad url": {func(s string) string {
			return strings.Replace(s, "http://192.168.1.2:16680/api/stun/rules", "ftp://x/", 1)
		}, "url 非法"},
		"both path selector": {func(s string) string {
			return strings.Replace(s, "selector: \"[*]\"", "selector: \"[*]\"\n      path: a.b", 1)
		}, "只能设置"},
		"neither path sel": {func(s string) string {
			return strings.Replace(s, "selector: \"[*]\"\n      name_field: \"name\"\n      value_field: \"state.publicAddr\"\n      status_field: \"state.status\"\n      status_ok: \"ok\"", "selector: \"\"", 1)
		}, "只能设置"},
		"bad path":          {func(s string) string { return strings.Replace(s, "selector: \"[*]\"", "selector: \"[*\"", 1) }, "selector"},
		"status without ok": {func(s string) string { return strings.Replace(s, "status_ok: \"ok\"", "", 1) }, "同时配置"},
		"bad protocol":      {func(s string) string { return strings.Replace(s, "protocol: vmess", "protocol: http", 1) }, "protocol"},
		"missing uuid": {func(s string) string {
			return strings.Replace(s, "uuid: \"00000000-0000-0000-0000-000000000000\"", "", 1)
		}, "uuid"},
		"missing host": {func(s string) string { return strings.Replace(s, "host: \"vpn.example.com\"", "", 1) }, "host"},
		"bad alter_id": {func(s string) string {
			return strings.Replace(s, "remark: \"nas-{PORT}\"", "remark: x\n      alter_id: 70000", 1)
		}, "alter_id"},
		"bad mode":         {func(s string) string { return strings.Replace(s, "mode: combined", "mode: x", 1) }, "mode"},
		"no template":      {func(s string) string { return strings.Replace(s, "template_file: \"./template.json\"", "", 1) }, "template_file"},
		"bad format":       {func(s string) string { return s + "\nformat: xml\n" }, "format"},
		"negative retries": {func(s string) string { return strings.Replace(s, "retries: 2", "retries: -1", 1) }, "retries"},
		"negative interval": {func(s string) string {
			return strings.Replace(s, "refresh_interval: \"1m\"", "refresh_interval: \"-1s\"", 1)
		}, "refresh_interval"},
		"bad duration": {func(s string) string { return strings.Replace(s, "timeout: \"10s\"", "timeout: \"abc\"", 1) }, "时长"},
	}
	for label, c := range cases {
		_, err := Parse([]byte(c.mut(base())))
		if err == nil {
			t.Errorf("%s: expected error", label)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not contain %q", label, err, c.want)
		}
	}
}

func TestTokenEmptyNotExpanded(t *testing.T) {
	// Empty token must remain empty even when TEST_SUB_TOKEN is unset.
	t.Setenv("TEST_GATELY_TOKEN", "gtl_x")
	yml := strings.Replace(sampleYAML, `token: "${TEST_SUB_TOKEN}"`, `token: ""`, 1)
	cfg, err := Parse([]byte(yml))
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if cfg.Token != "" {
		t.Errorf("token: %q", cfg.Token)
	}
}
