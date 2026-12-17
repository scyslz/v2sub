// Package v2ray renders a server config from a JSON template and writes it
// atomically with a backup. It never operates proxy processes.
package v2ray

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Mapping is one matched subscription rendered into the server config.
type Mapping struct {
	Name string
	Port int
	IP   string
	Key  string
}

type Template struct{ Raw string }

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

func Expand(raw string, m Mapping) string {
	r := strings.NewReplacer("{PORT}", strconv.Itoa(m.Port), "{NAME}", m.Name, "{IP}", m.IP, "{KEY}", m.Key)
	return r.Replace(raw)
}

func (t *Template) Validate() error {
	if strings.TrimSpace(t.Raw) == "" {
		return fmt.Errorf("v2ray 模板为空")
	}
	if !strings.Contains(t.Raw, "{PORT}") {
		return fmt.Errorf("模板必须包含 {PORT}")
	}
	doc, _, err := t.RenderMapping(Mapping{Name: "sample", Port: 12345})
	if err != nil {
		return err
	}
	in, err := Inbound(doc)
	if err != nil {
		return err
	}
	p, ok := in["port"].(json.Number)
	if !ok {
		n, ok2 := in["port"].(float64)
		if !ok2 || int(n) != 12345 {
			return fmt.Errorf("模板 inbounds[0].port 必须是 {PORT}")
		}
	} else if v, _ := p.Int64(); int(v) != 12345 {
		return fmt.Errorf("模板 inbounds[0].port 必须是 {PORT}")
	}
	return nil
}

func (t *Template) RenderMapping(m Mapping) (map[string]any, []byte, error) {
	if m.Port < 1 || m.Port > 65535 {
		return nil, nil, fmt.Errorf("端口 %d 超出范围", m.Port)
	}
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(Expand(t.Raw, m)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, nil, fmt.Errorf("渲染后的配置不是合法 JSON 对象: %v", err)
	}
	text, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return doc, append(text, '\n'), nil
}

func Inbound(doc map[string]any) (map[string]any, error) {
	in, ok := doc["inbounds"].([]any)
	if !ok || len(in) != 1 {
		return nil, fmt.Errorf("模板 inbounds 必须恰好一个元素")
	}
	m, ok := in[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("inbounds[0] 不是对象")
	}
	return m, nil
}

const CombinedFileName = "combined.json"

// BuildCombined merges all mappings into one config by appending each
// mapping's inbound to the first rendered config.
func (t *Template) BuildCombined(mappings []Mapping) ([]byte, error) {
	if len(mappings) == 0 {
		return nil, fmt.Errorf("没有可用的映射")
	}
	sorted := append([]Mapping(nil), mappings...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	var base map[string]any
	var inbounds []any
	seen := map[int]bool{}
	for _, m := range sorted {
		doc, _, err := t.RenderMapping(m)
		if err != nil {
			return nil, err
		}
		in, err := Inbound(doc)
		if err != nil {
			return nil, err
		}
		portNum, ok := in["port"].(json.Number)
		if !ok {
			return nil, fmt.Errorf("inbound port 不是数字")
		}
		port, _ := portNum.Int64()
		if int(port) != m.Port || seen[int(port)] {
			return nil, fmt.Errorf("端口无效或冲突: %d", port)
		}
		seen[int(port)] = true
		clone, _ := json.Marshal(in)
		var inCopy map[string]any
		_ = json.Unmarshal(clone, &inCopy)
		inbounds = append(inbounds, inCopy)
		if base == nil {
			base = doc
		}
	}
	base["inbounds"] = inbounds
	out, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

type NamedFile struct {
	Name string
	Data []byte
}

type Writer struct{ outDir string }

func NewWriter(opts WriteOptions) (*Writer, error) {
	if strings.TrimSpace(opts.OutputDir) == "" {
		return nil, fmt.Errorf("output_dir 不能为空")
	}
	return &Writer{outDir: opts.OutputDir}, nil
}

type WriteOptions struct{ OutputDir string }

// Apply atomically writes combined.json, keeping the previous version as .bak.
func (w *Writer) Apply(files []NamedFile) error {
	if len(files) == 0 {
		return fmt.Errorf("没有要写入的文件")
	}
	if err := os.MkdirAll(w.outDir, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		if f.Name != CombinedFileName || !json.Valid(f.Data) {
			return fmt.Errorf("非法输出文件 %s", f.Name)
		}
		target := filepath.Join(w.outDir, f.Name)
		if old, err := os.ReadFile(target); err == nil {
			if err := writeAtomic(target+".bak", old); err != nil {
				return err
			}
		}
		if err := writeAtomic(target, f.Data); err != nil {
			return err
		}
	}
	return nil
}

func writeAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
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
	return os.Rename(tmp.Name(), target)
}
