// Package config loads and validates the YAML configuration.
package config

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"v2sub/internal/extract"
)

// Duration is a time.Duration that decodes from YAML strings like "10s".
type Duration struct {
	time.Duration
}

// UnmarshalYAML accepts "10s" style strings (or plain integer seconds).
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			d.Duration = 0
			return nil
		}
		pd, perr := time.ParseDuration(s)
		if perr != nil {
			return fmt.Errorf("无效的时长 %q: %w", s, perr)
		}
		d.Duration = pd
		return nil
	}
	var n int64
	if err := value.Decode(&n); err == nil {
		d.Duration = time.Duration(n) * time.Second
		return nil
	}
	return fmt.Errorf("无效的时长（应为 \"10s\" 形式的字符串）")
}

// MarshalYAML renders the duration as a string.
func (d Duration) MarshalYAML() (any, error) {
	return d.Duration.String(), nil
}

// Config is the root configuration.
type Config struct {
	Listen          string         `yaml:"listen"`
	DataDir         string         `yaml:"data_dir"`
	OutputDir       string         `yaml:"output_dir"`
	RefreshInterval Duration       `yaml:"refresh_interval"`
	Token           string         `yaml:"token"`
	Format          string         `yaml:"format"`
	Providers       []Provider     `yaml:"providers"`
	Subscriptions   []Subscription `yaml:"subscriptions"`
	V2Ray           V2Ray          `yaml:"v2ray"`

	// Route prefixes for reverse-proxy integration. Defaults keep backward
	// compatibility: /api for management, /sub for subscriptions.
	AdminPrefix string `yaml:"admin_prefix"`
	SubPrefix   string `yaml:"sub_prefix"`

	// DiscoverServerPorts enables automatic discovery of v2ray/xray inbound
	// ports. Explicit config_files/config_dirs are read (preferred); when
	// discover_processes is true, config paths are also found by scanning the
	// command lines of running v2ray/xray processes via /proc. Discovered
	// ports are matched by inbound tag == subscription name. Explicit
	// subscriptions[].server_port still takes precedence.
	DiscoverServerPorts bool     `yaml:"discover_server_ports"`
	ConfigFiles         []string `yaml:"config_files"`
	ConfigDirs          []string `yaml:"config_dirs"`
	DiscoverProcesses   bool     `yaml:"discover_processes"`

	// AutoMatch enables pairing Gately STUN rules with discovered server
	// inbounds by targetPort. Matched rules are published automatically;
	// drifted ones are kept and marked, never auto-removed.
	AutoMatch bool `yaml:"auto_match"`
}

// Provider describes one upstream JSON API.
type Provider struct {
	Name        string            `yaml:"name"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Timeout     Duration          `yaml:"timeout"`
	Retries     int               `yaml:"retries"`
	MinInterval Duration          `yaml:"min_interval"`
	CacheTTL    Duration          `yaml:"cache_ttl"`
}

// PortSpec describes how to extract the dynamic port for a subscription.
type PortSpec struct {
	// Path mode: a single JSON path (dot path, [n], [*], {name}).
	Path string `yaml:"path"`
	// Selector mode: find an array, pick the element whose NameField == name.
	Selector     string `yaml:"selector"`
	NameField    string `yaml:"name_field"`
	ValueField   string `yaml:"value_field"`
	StatusField  string `yaml:"status_field"`
	StatusOK     string `yaml:"status_ok"`
	EnabledField string `yaml:"enabled_field"`
	IPField      string `yaml:"ip_field"`
}

// Client describes how to render the v2ray client share link.
type Client struct {
	Protocol string `yaml:"protocol"`
	Host     string `yaml:"host"`
	UUID     string `yaml:"uuid"`
	AlterID  int    `yaml:"alter_id"`
	Network  string `yaml:"network"`
	TLS      bool   `yaml:"tls"`
	Path     string `yaml:"path"`
	SNI      string `yaml:"sni"`
	Remark   string `yaml:"remark"`
	Flow     string `yaml:"flow"`
	Security string `yaml:"security"`
	Password string `yaml:"password"`
}

// Subscription maps a name to a dynamic port and a client profile.
type Subscription struct {
	Name     string   `yaml:"name"`
	Provider string   `yaml:"provider"`
	Port     PortSpec `yaml:"port"`
	Client   Client   `yaml:"client"`
	Format   string   `yaml:"format"`
	// ServerPort is the fixed port the v2ray server listens on. It must match
	// the STUN forward/local port and does not change when the public mapping
	// changes. The client subscription link still uses the dynamic public port
	// resolved from Port. Zero means use the dynamic port (legacy behaviour).
	ServerPort int `yaml:"server_port"`
}

// V2Ray controls server config generation. v2sub only writes files; it never
// starts, stops or reloads a proxy process (operation is out of scope).
type V2Ray struct {
	TemplateFile string `yaml:"template_file"`
	Mode         string `yaml:"mode"`
}

// NamePattern is the allowed subscription name pattern.
var NamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

var (
	envRe          = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	providerNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// expandEnv replaces ${VAR} with the environment value; a missing or empty
// variable is an error so that a misconfigured secret never silently becomes "".
func expandEnv(s string) (string, error) {
	var missing []string
	out := envRe.ReplaceAllStringFunc(s, func(m string) string {
		name := envRe.FindStringSubmatch(m)[1]
		v, ok := os.LookupEnv(name)
		if !ok || v == "" {
			missing = append(missing, name)
			return m
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("环境变量 %s 未设置或为空", strings.Join(missing, ", "))
	}
	return out, nil
}

// Load reads, expands and validates a YAML config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}
	return Parse(data)
}

// Parse decodes and validates YAML config bytes.
func Parse(data []byte) (*Config, error) {
	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ApplyDefaultsAndValidate fills defaults, expands environment references and
// checks all invariants. It is safe to call more than once.
func (c *Config) ApplyDefaultsAndValidate() error {
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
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
	c.Format = strings.ToLower(strings.TrimSpace(c.Format))
	if c.Format == "" {
		c.Format = "base64"
	}
	if c.Format != "base64" && c.Format != "json" {
		return fmt.Errorf("format 只能是 base64 或 json，当前为 %q", c.Format)
	}
	var perr error
	if c.AdminPrefix, perr = normalizePrefix(c.AdminPrefix, "/api"); perr != nil {
		return fmt.Errorf("admin_prefix: %w", perr)
	}
	if c.SubPrefix, perr = normalizePrefix(c.SubPrefix, "/sub"); perr != nil {
		return fmt.Errorf("sub_prefix: %w", perr)
	}
	if c.AdminPrefix == c.SubPrefix {
		return fmt.Errorf("admin_prefix 与 sub_prefix 不能相同")
	}
	if c.Token != "" {
		t, err := expandEnv(c.Token)
		if err != nil {
			return fmt.Errorf("token: %w", err)
		}
		c.Token = t
	}

	if len(c.Providers) == 0 {
		return fmt.Errorf("至少需要配置一个 provider")
	}
	providerNames := map[string]bool{}
	for i := range c.Providers {
		p := &c.Providers[i]
		p.Name = strings.TrimSpace(p.Name)
		if !providerNameRe.MatchString(p.Name) {
			return fmt.Errorf("providers[%d].name %q 非法（允许 [A-Za-z0-9._-]）", i, p.Name)
		}
		if providerNames[p.Name] {
			return fmt.Errorf("provider 名称重复: %q", p.Name)
		}
		providerNames[p.Name] = true

		u, err := expandEnv(strings.TrimSpace(p.URL))
		if err != nil {
			return fmt.Errorf("provider %q 的 url: %w", p.Name, err)
		}
		pu, err := url.Parse(u)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return fmt.Errorf("provider %q 的 url 非法（需要 http/https 绝对地址）: %q", p.Name, p.URL)
		}
		p.URL = u

		headers := make(map[string]string, len(p.Headers))
		for k, v := range p.Headers {
			if strings.TrimSpace(k) == "" {
				return fmt.Errorf("provider %q 含空的请求头名称", p.Name)
			}
			ev, err := expandEnv(v)
			if err != nil {
				return fmt.Errorf("provider %q 请求头 %s: %w", p.Name, k, err)
			}
			headers[httpCanonicalHeader(k)] = ev
		}
		p.Headers = headers

		if p.Timeout.Duration < 0 {
			return fmt.Errorf("provider %q 的 timeout 不能为负数", p.Name)
		}
		if p.Timeout.Duration == 0 {
			p.Timeout.Duration = 10 * time.Second
		}
		if p.Retries < 0 {
			return fmt.Errorf("provider %q 的 retries 不能为负数", p.Name)
		}
		if p.MinInterval.Duration < 0 || p.CacheTTL.Duration < 0 {
			return fmt.Errorf("provider %q 的 min_interval / cache_ttl 不能为负数", p.Name)
		}
	}

	if len(c.Subscriptions) == 0 && !c.AutoMatch {
		return fmt.Errorf("至少需要配置一个 subscription（auto_match 模式可省略）")
	}
	subNames := map[string]bool{}
	for i := range c.Subscriptions {
		s := &c.Subscriptions[i]
		s.Name = strings.TrimSpace(s.Name)
		if !NamePattern.MatchString(s.Name) {
			return fmt.Errorf("subscriptions[%d].name %q 非法（允许 [A-Za-z0-9._-]，长度 1-128）", i, s.Name)
		}
		if s.Name == "all" {
			return fmt.Errorf("subscription 名称不能为保留字 \"all\"")
		}
		if subNames[s.Name] {
			return fmt.Errorf("subscription 名称重复: %q", s.Name)
		}
		subNames[s.Name] = true
		if !providerNames[s.Provider] {
			return fmt.Errorf("subscription %q 引用了不存在的 provider %q", s.Name, s.Provider)
		}

		ps := &s.Port
		hasPath := strings.TrimSpace(ps.Path) != ""
		hasSelector := strings.TrimSpace(ps.Selector) != ""
		if hasPath == hasSelector {
			return fmt.Errorf("subscription %q 的 port 需要且只能设置 path 或 selector 之一", s.Name)
		}
		if hasPath {
			if err := extract.ValidatePath(ps.Path); err != nil {
				return fmt.Errorf("subscription %q 的 port.path: %w", s.Name, err)
			}
		} else {
			if err := extract.ValidatePath(ps.Selector); err != nil {
				return fmt.Errorf("subscription %q 的 port.selector: %w", s.Name, err)
			}
			if strings.TrimSpace(ps.NameField) == "" {
				return fmt.Errorf("subscription %q 使用 selector 时必须配置 port.name_field", s.Name)
			}
			if strings.TrimSpace(ps.ValueField) == "" {
				return fmt.Errorf("subscription %q 使用 selector 时必须配置 port.value_field", s.Name)
			}
			if err := extract.ValidatePath(ps.NameField); err != nil {
				return fmt.Errorf("subscription %q 的 port.name_field: %w", s.Name, err)
			}
			if err := extract.ValidatePath(ps.ValueField); err != nil {
				return fmt.Errorf("subscription %q 的 port.value_field: %w", s.Name, err)
			}
		}
		if (ps.StatusField == "") != (ps.StatusOK == "") {
			return fmt.Errorf("subscription %q 的 port.status_field 与 status_ok 必须同时配置或同时省略", s.Name)
		}
		for label, p := range map[string]string{
			"status_field":  ps.StatusField,
			"enabled_field": ps.EnabledField,
			"ip_field":      ps.IPField,
		} {
			if p == "" {
				continue
			}
			if err := extract.ValidatePath(p); err != nil {
				return fmt.Errorf("subscription %q 的 port.%s: %w", s.Name, label, err)
			}
		}

		cl := &s.Client
		cl.Protocol = strings.ToLower(strings.TrimSpace(cl.Protocol))
		switch cl.Protocol {
		case "vmess", "vless", "trojan":
		default:
			return fmt.Errorf("subscription %q 的 client.protocol 不支持 %q（支持 vmess/vless/trojan）", s.Name, cl.Protocol)
		}
		if strings.TrimSpace(cl.Host) == "" {
			return fmt.Errorf("subscription %q 缺少 client.host", s.Name)
		}
		if cl.Protocol == "vmess" || cl.Protocol == "vless" {
			if strings.TrimSpace(cl.UUID) == "" {
				return fmt.Errorf("subscription %q 缺少 client.uuid", s.Name)
			}
		}
		if cl.Protocol == "trojan" && strings.TrimSpace(cl.UUID) == "" && strings.TrimSpace(cl.Password) == "" {
			return fmt.Errorf("subscription %q 的 trojan 需要 client.uuid 或 client.password", s.Name)
		}
		if cl.AlterID < 0 || cl.AlterID > 65535 {
			return fmt.Errorf("subscription %q 的 client.alter_id 超出范围 0-65535", s.Name)
		}
		if cl.Network == "" {
			cl.Network = "tcp"
		}
		s.Format = strings.ToLower(strings.TrimSpace(s.Format))
		if s.Format != "" && s.Format != "base64" && s.Format != "json" {
			return fmt.Errorf("subscription %q 的 format 只能是 base64 或 json", s.Name)
		}
		if s.ServerPort < 0 || s.ServerPort > 65535 {
			return fmt.Errorf("subscription %q 的 server_port 超出范围 0-65535（0 表示沿用动态端口）", s.Name)
		}
	}

	v := &c.V2Ray
	v.Mode = strings.ToLower(strings.TrimSpace(v.Mode))
	if v.Mode == "" {
		v.Mode = "combined"
	}
	if v.Mode != "combined" && v.Mode != "per_mapping" {
		return fmt.Errorf("v2ray.mode 只能是 combined 或 per_mapping，当前为 %q", v.Mode)
	}
	if strings.TrimSpace(v.TemplateFile) == "" {
		return fmt.Errorf("必须配置 v2ray.template_file")
	}
	return nil
}

// normalizePrefix turns a configured path prefix into a canonical "/x/y"
// form (leading slash, no trailing slash). Empty means use def.
func normalizePrefix(raw, def string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return def, nil
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = strings.TrimRight(s, "/")
	if s == "" || strings.Contains(s, "?") || strings.Contains(s, "#") || strings.Contains(s, "//") {
		return "", fmt.Errorf("非法的路径前缀 %q", raw)
	}
	for _, part := range strings.Split(s, "/")[1:] {
		if part == "." || part == ".." {
			return "", fmt.Errorf("路径前缀含非法段 %q", raw)
		}
	}
	return s, nil
}

// httpCanonicalHeader canonicalises a header name like textproto.CanonicalMIMEHeaderKey
// without rejecting unusual names.
func httpCanonicalHeader(k string) string {
	k = strings.TrimSpace(k)
	parts := strings.Split(k, "-")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
	}
	return strings.Join(parts, "-")
}
