// Package config loads the minimal v2sub configuration (auto-match only).
package config

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the root configuration. v2sub only runs in auto_match mode: a
// single Gately upstream, local proxy config discovery, and targetPort matching.
type Config struct {
	Listen          string   `yaml:"listen"`
	DataDir         string   `yaml:"data_dir"`
	OutputDir       string   `yaml:"output_dir"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	Token           string   `yaml:"token"`
	AdminPrefix     string   `yaml:"admin_prefix"`
	SubPrefix       string   `yaml:"sub_prefix"`

	DiscoverServerPorts bool     `yaml:"discover_server_ports"`
	ConfigFiles         []string `yaml:"config_files"`
	ConfigDirs          []string `yaml:"config_dirs"`
	DiscoverProcesses   bool     `yaml:"discover_processes"`
	AutoMatch           bool     `yaml:"auto_match"`

	Provider Provider `yaml:"provider"`
	V2Ray    V2Ray    `yaml:"v2ray"`
}

// Provider is the single Gately STUN API upstream.
type Provider struct {
	Name    string            `yaml:"name"`
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers"`
	Timeout Duration          `yaml:"timeout"`
}

// V2Ray controls server config generation. v2sub only writes files.
type V2Ray struct {
	TemplateFile string `yaml:"template_file"`
	Mode         string `yaml:"mode"`
}

// Duration decodes strings like "30s" (or integer seconds).
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(v *yaml.Node) error {
	var s string
	if err := v.Decode(&s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			d.Duration = 0
			return nil
		}
		pd, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("无效的时长 %q: %w", s, err)
		}
		d.Duration = pd
		return nil
	}
	var n int64
	if err := v.Decode(&n); err == nil {
		d.Duration = time.Duration(n) * time.Second
		return nil
	}
	return fmt.Errorf("无效的时长")
}

var (
	envRe      = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	prefixRe   = regexp.MustCompile(`^/[A-Za-z0-9._~/-]+$`)
	providerRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

func expandEnv(s string) (string, error) {
	var missing []string
	out := envRe.ReplaceAllStringFunc(s, func(m string) string {
		name := envRe.FindStringSubmatch(m)[1]
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v
		}
		missing = append(missing, name)
		return m
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("环境变量 %s 未设置或为空", strings.Join(missing, ", "))
	}
	return out, nil
}

// Load reads and validates a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}
	return Parse(b)
}

// Parse decodes and validates config bytes.
func Parse(data []byte) (*Config, error) {
	c := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate() error {
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.OutputDir == "" {
		c.OutputDir = "./out"
	}
	if c.RefreshInterval.Duration < 0 {
		return fmt.Errorf("refresh_interval 不能为负数")
	}
	if c.RefreshInterval.Duration == 0 {
		c.RefreshInterval.Duration = time.Minute
	}
	if c.Token != "" {
		t, err := expandEnv(c.Token)
		if err != nil {
			return fmt.Errorf("token: %w", err)
		}
		c.Token = t
	}

	var err error
	if c.AdminPrefix, err = normalizePrefix(c.AdminPrefix, "/api"); err != nil {
		return fmt.Errorf("admin_prefix: %w", err)
	}
	if c.SubPrefix, err = normalizePrefix(c.SubPrefix, "/sub"); err != nil {
		return fmt.Errorf("sub_prefix: %w", err)
	}
	if c.AdminPrefix == c.SubPrefix {
		return fmt.Errorf("admin_prefix 与 sub_prefix 不能相同")
	}

	// v2sub only runs in auto_match mode.
	c.AutoMatch = true

	p := &c.Provider
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		p.Name = "gately"
	}
	if !providerRe.MatchString(p.Name) {
		return fmt.Errorf("provider.name %q 非法", p.Name)
	}
	u, err := expandEnv(strings.TrimSpace(p.URL))
	if err != nil {
		return fmt.Errorf("provider.url: %w", err)
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("provider.url 需要 http/https 绝对地址")
	}
	p.URL = u
	for k, v := range p.Headers {
		ev, err := expandEnv(v)
		if err != nil {
			return fmt.Errorf("provider 请求头 %s: %w", k, err)
		}
		p.Headers[k] = ev
	}
	if p.Timeout.Duration <= 0 {
		p.Timeout.Duration = 10 * time.Second
	}

	v := &c.V2Ray
	if strings.TrimSpace(v.TemplateFile) == "" {
		return fmt.Errorf("必须配置 v2ray.template_file")
	}
	v.Mode = "combined"
	return nil
}

func normalizePrefix(raw, def string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return def, nil
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = strings.TrimRight(s, "/")
	if !prefixRe.MatchString(s) || strings.Contains(s, "//") || strings.Contains(s, "/../") || strings.HasSuffix(s, "/..") {
		return "", fmt.Errorf("非法的路径前缀 %q", raw)
	}
	return s, nil
}
