// Package v2ray renders v2ray server configs from a JSON template and writes
// them atomically with backups.
package v2ray

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Mapping is one usable subscription to render into the server config.
type Mapping struct {
	Name string
	Port int
	IP   string
	Key  string
}

// Template is a parsed server config template.
type Template struct {
	Raw string
}

// LoadTemplate reads a template file.
func LoadTemplate(path string) (*Template, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 v2ray 模板失败: %w", err)
	}
	t := &Template{Raw: string(b)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// NewTemplate builds a template from raw text (validated by Validate).
func NewTemplate(raw string) *Template { return &Template{Raw: raw} }

// Expand substitutes placeholders in template text.
func Expand(raw string, m Mapping) string {
	r := strings.NewReplacer(
		"{PORT}", strconv.Itoa(m.Port),
		"{NAME}", m.Name,
		"{IP}", m.IP,
		"{KEY}", m.Key,
	)
	return r.Replace(raw)
}

// RenderMapping renders the template for one mapping and returns the parsed
// JSON document together with its canonical text.
func (t *Template) RenderMapping(m Mapping) (map[string]any, []byte, error) {
	if m.Port < 1 || m.Port > 65535 {
		return nil, nil, fmt.Errorf("映射 %q 的端口 %d 超出范围 1-65535", m.Name, m.Port)
	}
	expanded := Expand(t.Raw, m)
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(expanded))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, fmt.Errorf("映射 %q 渲染后的 v2ray 配置不是合法 JSON 对象: %w", m.Name, err)
	}
	if doc == nil {
		return nil, nil, fmt.Errorf("映射 %q 渲染后的 v2ray 配置为空", m.Name)
	}
	// Reject trailing content.
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, nil, fmt.Errorf("映射 %q 渲染后的 v2ray 配置 JSON 后存在多余内容", m.Name)
	}
	text, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("映射 %q 序列化 v2ray 配置失败: %w", m.Name, err)
	}
	return doc, append(text, '\n'), nil
}

// Validate checks that the template contains {PORT} and renders to valid JSON
// for a sample mapping.
func (t *Template) Validate() error {
	if strings.TrimSpace(t.Raw) == "" {
		return fmt.Errorf("v2ray 模板为空")
	}
	if !strings.Contains(t.Raw, "{PORT}") {
		return fmt.Errorf("v2ray 模板必须包含 {PORT} 占位符")
	}
	doc, _, err := t.RenderMapping(Mapping{Name: "sample", Port: 12345, IP: "127.0.0.1", Key: "sample-key"})
	if err != nil {
		return fmt.Errorf("v2ray 模板校验失败: %w", err)
	}
	in, err := Inbound(doc)
	if err != nil {
		return fmt.Errorf("v2ray 模板校验失败: %w", err)
	}
	if p, ok := inboundPort(in); !ok || p != 12345 {
		return fmt.Errorf("v2ray 模板校验失败: inbounds[0].port 必须是 {PORT} 占位符（渲染后得到 %v）", in["port"])
	}
	return nil
}

// Inbound returns the (single) inbound of a rendered config.
func Inbound(doc map[string]any) (map[string]any, error) {
	inb, ok := doc["inbounds"].([]any)
	if !ok || len(inb) == 0 {
		return nil, fmt.Errorf("模板缺少 inbounds 数组")
	}
	if len(inb) != 1 {
		return nil, fmt.Errorf("模板的 inbounds 必须恰好包含 1 个元素（当前 %d 个），多入站请用多个映射", len(inb))
	}

	m, ok := inb[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("模板 inbounds[0] 不是对象")
	}
	return m, nil
}

// inboundPort extracts the numeric port of an inbound.
func inboundPort(in map[string]any) (int, bool) {
	v, ok := in["port"]
	if !ok {
		return 0, false
	}
	switch t := v.(type) {
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case float64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(t)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func cloneJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = cloneJSON(vv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = cloneJSON(vv)
		}
		return out
	default:
		return v
	}
}

func canonical(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// BuildCombined renders all mappings and merges them into one v2ray config.
//
// Merge rule: every mapping renders the full template to a valid config; the
// base is the first mapping's config and the other mappings each contribute
// their single inbound (appended to inbounds). All other top-level fields must
// be identical across mappings, otherwise an error is returned. A port may
// only be used once across the combined config (including fixed ports already
// present in the template).
func (t *Template) BuildCombined(mappings []Mapping) ([]byte, error) {
	if len(mappings) == 0 {
		return nil, fmt.Errorf("没有可用的映射，无法生成 combined 配置")
	}
	sorted := append([]Mapping(nil), mappings...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	portOwner := map[int]string{}
	checkPort := func(port int, who string) error {
		if port < 1 || port > 65535 {
			return fmt.Errorf("端口 %d 超出范围 1-65535（%s）", port, who)
		}
		if prev, exists := portOwner[port]; exists {
			return fmt.Errorf("端口冲突: 端口 %d 同时被 %s 和 %s 使用", port, prev, who)
		}
		portOwner[port] = who
		return nil
	}

	var base map[string]any
	var baseRest map[string]string
	var inbounds []any
	for _, m := range sorted {
		doc, _, err := t.RenderMapping(m)
		if err != nil {
			return nil, err
		}
		in, err := Inbound(doc)
		if err != nil {
			return nil, fmt.Errorf("映射 %q: %w", m.Name, err)
		}
		// The template's inbound port must equal the mapping's port, otherwise
		// {PORT} has not been placed on the inbound.
		p, ok := inboundPort(in)
		if !ok {
			return nil, fmt.Errorf("映射 %q: 模板 inbounds[0].port 不是数字（渲染后为 %v）", m.Name, in["port"])
		}
		if p != m.Port {
			return nil, fmt.Errorf("映射 %q: 模板 inbounds[0].port=%d 与映射端口 %d 不一致（请确认模板在 inbounds[0].port 使用 {PORT}）", m.Name, p, m.Port)
		}
		if err := checkPort(p, "映射 "+m.Name); err != nil {
			return nil, err
		}
		tag, _ := in["tag"].(string)
		who := "映射 " + m.Name
		if tag != "" {
			who = fmt.Sprintf("映射 %s（tag=%s）", m.Name, tag)
		}
		// Replace the placeholder owner name with tag info for conflict messages.
		portOwner[p] = who

		rest := map[string]string{}
		for k, v := range doc {
			if k == "inbounds" {
				continue
			}
			rest[k] = canonical(v)
		}
		if base == nil {
			base = doc
			baseRest = rest
			inbounds = append(inbounds, cloneJSON(in))
			continue
		}
		for k, cv := range rest {
			if bv, ok := baseRest[k]; !ok || bv != cv {
				return nil, fmt.Errorf("映射 %q 的顶层字段 %q 与首个映射 %q 不一致，无法合并为 combined 配置（动态内容只能放在 inbounds 中）", m.Name, k, sorted[0].Name)
			}
		}
		for k := range baseRest {
			if _, ok := rest[k]; !ok {
				return nil, fmt.Errorf("映射 %q 缺少顶层字段 %q，无法合并为 combined 配置", m.Name, k)
			}
		}
		inbounds = append(inbounds, cloneJSON(in))
	}

	// Fixed ports in non-inbound sections (e.g. api, stats) must not collide.
	for _, port := range collectFixedPorts(base) {
		if owner, exists := portOwner[port]; exists {
			return nil, fmt.Errorf("端口冲突: 端口 %d 同时被 %s 和模板固定配置使用", port, owner)
		}
	}

	base["inbounds"] = inbounds
	out, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 combined v2ray 配置失败: %w", err)
	}
	out = append(out, '\n')
	if !json.Valid(out) {
		return nil, fmt.Errorf("生成的 combined v2ray 配置不是合法 JSON")
	}
	return out, nil
}

// collectFixedPorts returns numeric ports found under inbounds[*].settings
// arrays named "vnext"/"servers" (outbound-style fixed ports). It is a light
// best-effort check for collisions with mapping ports.
func collectFixedPorts(doc map[string]any) []int {
	var ports []int
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, vv := range t {
				if k == "port" {
					if p, ok := inboundPort(map[string]any{"port": vv}); ok {
						ports = append(ports, p)
					}
				} else {
					walk(vv)
				}
			}
		case []any:
			for _, vv := range t {
				walk(vv)
			}
		}
	}
	for k, v := range doc {
		if k == "inbounds" {
			continue
		}
		walk(v)
	}
	return ports
}

// NamedFile is one generated output file.
type NamedFile struct {
	Name string
	Data []byte
}

// BuildPerMapping renders one config per mapping.
func (t *Template) BuildPerMapping(mappings []Mapping) ([]NamedFile, error) {
	if len(mappings) == 0 {
		return nil, fmt.Errorf("没有可用的映射，无法生成 per_mapping 配置")
	}
	sorted := append([]Mapping(nil), mappings...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	seen := map[int]string{}
	files := make([]NamedFile, 0, len(sorted))
	for _, m := range sorted {
		if prev, dup := seen[m.Port]; dup {
			return nil, fmt.Errorf("端口冲突: 端口 %d 同时被 %s 和 %s 使用", m.Port, prev, m.Name)
		}
		seen[m.Port] = m.Name
		doc, text, err := t.RenderMapping(m)
		if err != nil {
			return nil, err
		}
		in, err := Inbound(doc)
		if err != nil {
			return nil, fmt.Errorf("映射 %q: %w", m.Name, err)
		}
		p, ok := inboundPort(in)
		if !ok {
			return nil, fmt.Errorf("映射 %q: 模板 inbounds[0].port 不是数字（渲染后为 %v）", m.Name, in["port"])
		}
		if p != m.Port {
			return nil, fmt.Errorf("映射 %q: 模板 inbounds[0].port=%d 与映射端口 %d 不一致", m.Name, p, m.Port)
		}
		if !json.Valid(text) {
			return nil, fmt.Errorf("映射 %q 生成的 v2ray 配置不是合法 JSON", m.Name)
		}
		files = append(files, NamedFile{Name: m.Name + ".json", Data: text})
	}
	return files, nil
}

// CombinedFileName is the output file name for combined mode.
const CombinedFileName = "combined.json"

// manifestName tracks files generated by this service.
const manifestName = ".v2sub-manifest.json"

// WriteOptions controls how files are applied.
type WriteOptions struct {
	OutputDir  string
	Apply      string // write_only | reload_cmd | restart_cmd
	ReloadCmd  string
	RestartCmd string
	// CommandTimeout bounds the reload/restart command; default 30s.
	CommandTimeout time.Duration
	// Run executes a shell command; overridden in tests. Defaults to sh -c.
	Run func(ctx context.Context, command string) error
}

// Writer applies generated configs to an output directory.
type Writer struct {
	opts WriteOptions
}

// NewWriter validates options and returns a Writer.
func NewWriter(opts WriteOptions) (*Writer, error) {
	if strings.TrimSpace(opts.OutputDir) == "" {
		return nil, fmt.Errorf("output_dir 不能为空")
	}
	switch opts.Apply {
	case "", "write_only":
		opts.Apply = "write_only"
	case "reload_cmd":
		if strings.TrimSpace(opts.ReloadCmd) == "" {
			return nil, fmt.Errorf("apply=reload_cmd 需要 reload_cmd")
		}
	case "restart_cmd":
		if strings.TrimSpace(opts.RestartCmd) == "" {
			return nil, fmt.Errorf("apply=restart_cmd 需要 restart_cmd")
		}
	default:
		return nil, fmt.Errorf("未知的 apply 模式 %q", opts.Apply)
	}
	if opts.CommandTimeout <= 0 {
		opts.CommandTimeout = 30 * time.Second
	}
	return &Writer{opts: opts}, nil
}

// ApplyResult describes the files written and whether a command ran.
type ApplyResult struct {
	Files      []string `json:"files"`
	Removed    []string `json:"removed"`
	CommandRan string   `json:"command_ran,omitempty"`
}

// Apply atomically writes all files (keeping the previous version of each as
// "<name>.bak") and then optionally invokes reload/restart. Files listed in the
// previous manifest but no longer generated (mode change or mapping removed)
// are removed. Nothing is written if validation of file names fails.
func (w *Writer) Apply(ctx context.Context, files []NamedFile) (ApplyResult, error) {
	var res ApplyResult
	if len(files) == 0 {
		return res, fmt.Errorf("没有要写入的文件")
	}
	seen := map[string]bool{}
	for _, f := range files {
		if err := validateFileName(f.Name); err != nil {
			return res, err
		}
		if seen[f.Name] {
			return res, fmt.Errorf("输出文件名重复: %s", f.Name)
		}
		seen[f.Name] = true
		if !json.Valid(f.Data) {
			return res, fmt.Errorf("输出文件 %s 不是合法 JSON，已中止写入", f.Name)
		}
	}
	if err := os.MkdirAll(w.opts.OutputDir, 0o755); err != nil {
		return res, fmt.Errorf("创建 output_dir 失败: %w", err)
	}

	prev := w.readManifest()
	for _, f := range files {
		target := filepath.Join(w.opts.OutputDir, f.Name)
		if err := writeAtomicWithBackup(target, f.Data); err != nil {
			return res, fmt.Errorf("写入 %s 失败: %w", f.Name, err)
		}
		res.Files = append(res.Files, f.Name)
	}
	// Remove files that we generated before but no longer generate.
	for _, name := range prev {
		if seen[name] {
			continue
		}
		if validateFileName(name) != nil {
			continue
		}
		target := filepath.Join(w.opts.OutputDir, name)
		if err := os.Remove(target); err == nil {
			res.Removed = append(res.Removed, name)
			_ = os.Remove(target + ".bak")
		}
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	manifest, _ := json.Marshal(names)
	if err := writeAtomic(filepath.Join(w.opts.OutputDir, manifestName), manifest); err != nil {
		return res, fmt.Errorf("写入清单失败: %w", err)
	}

	var cmd string
	switch w.opts.Apply {
	case "reload_cmd":
		cmd = w.opts.ReloadCmd
	case "restart_cmd":
		cmd = w.opts.RestartCmd
	}
	if cmd != "" {
		cctx, cancel := context.WithTimeout(ctx, w.opts.CommandTimeout)
		defer cancel()
		run := w.opts.Run
		if run == nil {
			run = defaultRun
		}
		if err := run(cctx, cmd); err != nil {
			return res, fmt.Errorf("配置文件已写入，但执行 %s 命令失败: %w", w.opts.Apply, err)
		}
		res.CommandRan = w.opts.Apply
	}
	return res, nil
}

func defaultRun(ctx context.Context, command string) error {
	c := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = &out
	err := c.Run()
	if err != nil {
		msg := strings.TrimSpace(out.String())
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func validateFileName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("非法的输出文件名 %q", name)
	}
	if filepath.Base(name) != name {
		return fmt.Errorf("非法的输出文件名 %q", name)
	}
	return nil
}

func (w *Writer) readManifest() []string {
	b, err := os.ReadFile(filepath.Join(w.opts.OutputDir, manifestName))
	if err != nil {
		return nil
	}
	var names []string
	if json.Unmarshal(b, &names) != nil {
		return nil
	}
	return names
}

// writeAtomicWithBackup writes data to target atomically; if target exists its
// previous content is first saved atomically to target+".bak".
func writeAtomicWithBackup(target string, data []byte) error {
	if old, err := os.ReadFile(target); err == nil {
		if err := writeAtomic(target+".bak", old); err != nil {
			return fmt.Errorf("写入备份失败: %w", err)
		}
	}
	return writeAtomic(target, data)
}

// writeAtomic writes data to a temp file in the same directory, fsyncs it and
// renames it over target.
func writeAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(target)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
