package config

import (
	"strings"
	"testing"
)

const sampleYAML = `
listen: "0.0.0.0:8080"
data_dir: "./data"
output_dir: "./out"
refresh_interval: "30s"
token: "${TEST_TOKEN}"
admin_prefix: "/api"
sub_prefix: "/sub"
discover_server_ports: true
discover_processes: true
config_files: ["/etc/xray/config.json"]
auto_match: true
provider:
  name: gately
  url: "http://127.0.0.1:16680/api/stun/rules"
  headers:
    Authorization: "Bearer ${TEST_GATELY}"
v2ray:
  template_file: "./template.json"
`

func TestParse(t *testing.T) {
	t.Setenv("TEST_TOKEN", "sub-secret")
	t.Setenv("TEST_GATELY", "gtl_abc")
	c, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "sub-secret" || c.Provider.Headers["Authorization"] != "Bearer gtl_abc" {
		t.Errorf("env expansion: %+v", c)
	}
	if !c.AutoMatch || c.AdminPrefix != "/api" || c.SubPrefix != "/sub" {
		t.Errorf("modes/prefixes: %+v", c)
	}
	if len(c.ConfigFiles) != 1 || c.RefreshInterval.Duration.String() != "30s" {
		t.Errorf("discovery/refresh: %+v", c)
	}
}

func TestValidation(t *testing.T) {
	base := func() string {
		t.Setenv("TEST_TOKEN", "sub-secret")
		t.Setenv("TEST_GATELY", "gtl_abc")
		return sampleYAML
	}
	cases := []struct {
		mut  func(string) string
		want string
	}{
		{func(s string) string { return s + "\nbogus: 1\n" }, "解析配置"},
		{func(s string) string { return strings.Replace(s, "sub_prefix: \"/sub\"", "sub_prefix: \"/api\"", 1) }, "不能相同"},
		{func(s string) string { return strings.Replace(s, "http://127.0.0.1:16680", "ftp://x", 1) }, "http/https"},
		{func(s string) string { return strings.Replace(s, "template_file: \"./template.json\"", "", 1) }, "template_file"},
		{func(s string) string { return strings.Replace(s, "${TEST_GATELY}", "${MISSING_X}", 1) }, "环境变量"},
	}
	for _, tc := range cases {
		if _, err := Parse([]byte(tc.mut(base()))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}
