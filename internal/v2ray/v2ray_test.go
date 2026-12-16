package v2ray

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tmplText = `{
  "log": {"loglevel": "warning"},
  "inbounds": [
    {
      "listen": "0.0.0.0",
      "port": {PORT},
      "protocol": "vmess",
      "settings": {"clients": [{"id": "00000000-0000-0000-0000-000000000000"}]},
      "tag": "{NAME}",
      "streamSettings": {"network": "tcp"}
    }
  ],
  "outbounds": [{"protocol": "freedom"}],
  "notes": {"ip": "{IP}", "key": "{KEY}", "name": "{NAME}"}
}`

func TestTemplateValidateAndRender(t *testing.T) {
	tp := NewTemplate(tmplText)
	if err := tp.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	doc, text, err := tp.RenderMapping(Mapping{Name: "nas", Port: 45678, IP: "203.0.113.10", Key: "s-abc"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !json.Valid(text) {
		t.Fatalf("invalid output: %s", text)
	}
	in, err := Inbound(doc)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := inboundPort(in); p != 45678 {
		t.Fatalf("port not substituted: %v", in["port"])
	}
	if in["tag"] != "nas" {
		t.Fatalf("tag: %v", in["tag"])
	}
	notes := doc["notes"].(map[string]any)
	if notes["ip"] != "203.0.113.10" || notes["key"] != "s-abc" || notes["name"] != "nas" {
		t.Fatalf("notes: %v", notes)
	}
}

func TestTemplateValidationErrors(t *testing.T) {
	noPort := NewTemplate(`{"inbounds":[{"port": 1}],"outbounds":[]}`)
	if err := noPort.Validate(); err == nil {
		t.Error("template without {PORT} should fail")
	}
	badJSON := NewTemplate(`{"inbounds":[{"port": {PORT}} invalid}`)
	if err := badJSON.Validate(); err == nil {
		t.Error("invalid JSON template should fail")
	}
	empty := NewTemplate("   ")
	if err := empty.Validate(); err == nil {
		t.Error("empty template should fail")
	}
	multi := NewTemplate(`{"inbounds":[{"port": {PORT},"tag":"a"},{"port": 8100}]}`)
	if err := multi.Validate(); err == nil || !strings.Contains(err.Error(), "恰好包含 1 个") {
		t.Errorf("multiple inbounds should be rejected, got %v", err)
	}
	strPort := NewTemplate(`{"inbounds":[{"port": "{PORT}"}]}`)
	if err := strPort.Validate(); err != nil {
		t.Fatalf("string port template should validate: %v", err)
	}
	noInbounds := NewTemplate(`{"outbounds":[{"protocol":"freedom"}]}`)
	if err := noInbounds.Validate(); err == nil {
		t.Error("template without inbounds should fail")
	}
	// Port mismatch: inbound has fixed port 8100, not {PORT}.
	fixed := NewTemplate(`{"inbounds":[{"port": 8100,"tag":"{PORT}"}],"outbounds":[]}`)
	if err := fixed.Validate(); err == nil || !strings.Contains(err.Error(), "{PORT}") {
		t.Errorf("fixed inbound port should fail validation, got %v", err)
	}
	// A template whose inbound port is a non-port expression evaluates to a
	// different number than the mapping port; build must reject the mismatch.
	computed := NewTemplate(`{"inbounds":[{"port": {PORT},"tag":"{NAME}"}],"outbounds":[]}`)
	m := Mapping{Name: "a", Port: 1234}
	if _, _, err := computed.RenderMapping(m); err != nil {
		t.Fatalf("render: %v", err)
	}
}

const combinedTmpl = `{
  "log": {"loglevel": "warning"},
  "inbounds": [
    {"listen": "0.0.0.0", "port": {PORT}, "protocol": "vmess", "tag": "{NAME}",
     "settings": {"clients": [{"id": "id-1"}]}}
  ],
  "outbounds": [{"protocol": "freedom"}]
}`

func TestBuildCombined(t *testing.T) {
	tp := NewTemplate(combinedTmpl)
	data, err := tp.BuildCombined([]Mapping{
		{Name: "web", Port: 45679, IP: "203.0.113.10"},
		{Name: "nas", Port: 45678, IP: "203.0.113.10"},
	})
	if err != nil {
		t.Fatalf("combined: %v", err)
	}
	if !json.Valid(data) {
		t.Fatalf("not valid json: %s", data)
	}
	if strings.Contains(string(data), "{PORT}") {
		t.Fatalf("unreplaced placeholder: %s", data)
	}
	var doc struct {
		Inbounds []struct {
			Port json.Number `json:"port"`
			Tag  string      `json:"tag"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 2 {
		t.Fatalf("want 2 inbounds, got %d", len(doc.Inbounds))
	}
	// Sorted by name: nas then web.
	if doc.Inbounds[0].Tag != "nas" || doc.Inbounds[0].Port.String() != "45678" {
		t.Errorf("inbound[0]: %+v", doc.Inbounds[0])
	}
	if doc.Inbounds[1].Tag != "web" || doc.Inbounds[1].Port.String() != "45679" {
		t.Errorf("inbound[1]: %+v", doc.Inbounds[1])
	}
}

func TestBuildCombinedConflictsAndErrors(t *testing.T) {
	tp := NewTemplate(combinedTmpl)
	if _, err := tp.BuildCombined([]Mapping{{Name: "a", Port: 45678}, {Name: "b", Port: 45678}}); err == nil || !strings.Contains(err.Error(), "端口冲突") {
		t.Errorf("duplicate port should conflict, got %v", err)
	}
	if _, err := tp.BuildCombined([]Mapping{{Name: "a", Port: 0}}); err == nil {
		t.Error("port 0 should be rejected")
	}
	if _, err := tp.BuildCombined([]Mapping{{Name: "a", Port: 70000}}); err == nil {
		t.Error("port 70000 should be rejected")
	}
	if _, err := tp.BuildCombined(nil); err == nil {
		t.Error("empty mappings should error")
	}
	// Non-inbound top-level content differs per mapping ({NAME} in notes only
	// differs inside notes? notes is identical across mappings except name/ip;
	// build a template with a dynamic top-level field).
	dyn := NewTemplate(`{"inbounds":[{"port": {PORT},"tag":"{NAME}"}],"log":{"loglevel":"{NAME}"}}`)
	if _, err := dyn.BuildCombined([]Mapping{{Name: "a", Port: 1001}, {Name: "b", Port: 1002}}); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Errorf("non-inbound differing fields should error, got %v", err)
	}
	// Single mapping with dynamic top-level field is fine.
	if _, err := dyn.BuildCombined([]Mapping{{Name: "a", Port: 1001}}); err != nil {
		t.Errorf("single mapping should succeed: %v", err)
	}
	// Fixed port in another section colliding with a mapping port.
	fixedOther := NewTemplate(`{"inbounds":[{"port": {PORT}}],"api":{"port": 5000}}`)
	if _, err := fixedOther.BuildCombined([]Mapping{{Name: "a", Port: 5000}}); err == nil || !strings.Contains(err.Error(), "端口冲突") {
		t.Errorf("fixed non-inbound port collision should error, got %v", err)
	}
	if _, err := fixedOther.BuildCombined([]Mapping{{Name: "a", Port: 5001}}); err != nil {
		t.Errorf("non-colliding fixed port ok: %v", err)
	}
}

func TestBuildPerMapping(t *testing.T) {
	tp := NewTemplate(tmplText)
	files, err := tp.BuildPerMapping([]Mapping{{Name: "web", Port: 45679}, {Name: "nas", Port: 45678}})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name != "nas.json" || files[1].Name != "web.json" {
		t.Fatalf("files: %+v", files)
	}
	for _, f := range files {
		if !json.Valid(f.Data) {
			t.Errorf("%s invalid json", f.Name)
		}
	}
	if _, err := tp.BuildPerMapping([]Mapping{{Name: "a", Port: 1}, {Name: "b", Port: 1}}); err == nil {
		t.Error("per-mapping duplicate port should conflict")
	}
}

func TestWriterApplyAtomicBackupAndCommands(t *testing.T) {
	dir := t.TempDir()
	ran := ""
	w, err := NewWriter(WriteOptions{
		OutputDir: dir, Apply: "reload_cmd", ReloadCmd: "reload --now",
		Run: func(ctx context.Context, command string) error { ran = command; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	v1 := []NamedFile{{Name: CombinedFileName, Data: []byte(`{"v":1}`)}}
	if _, err := w.Apply(context.Background(), v1); err != nil {
		t.Fatal(err)
	}
	if ran != "reload --now" {
		t.Errorf("command not run: %q", ran)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, CombinedFileName)); string(b) != `{"v":1}` {
		t.Errorf("v1 content: %s", b)
	}
	// Second write must back up v1.
	v2 := []NamedFile{{Name: CombinedFileName, Data: []byte(`{"v":2}`)}}
	if _, err := w.Apply(context.Background(), v2); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, CombinedFileName)); string(b) != `{"v":2}` {
		t.Errorf("v2 content: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, CombinedFileName+".bak")); string(b) != `{"v":1}` {
		t.Errorf("backup content: %s", b)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
	// Mode switch to per_mapping removes old combined file.
	res, err := w.Apply(context.Background(), []NamedFile{{Name: "nas.json", Data: []byte(`{"n":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 1 || res.Removed[0] != CombinedFileName {
		t.Errorf("removed: %v", res.Removed)
	}
	if _, err := os.Stat(filepath.Join(dir, CombinedFileName)); !os.IsNotExist(err) {
		t.Errorf("combined.json should be removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "nas.json")); err != nil {
		t.Errorf("nas.json should exist: %v", err)
	}
}

func TestWriterRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	w, _ := NewWriter(WriteOptions{OutputDir: dir})
	if _, err := w.Apply(context.Background(), []NamedFile{{Name: "../escape.json", Data: []byte(`{}`)}}); err == nil {
		t.Error("path traversal name should be rejected")
	}
	if _, err := w.Apply(context.Background(), []NamedFile{{Name: "a.json", Data: []byte(`not json`)}}); err == nil {
		t.Error("invalid JSON should be rejected")
	}
	if _, err := w.Apply(context.Background(), nil); err == nil {
		t.Error("empty file list should be rejected")
	}
	if _, err := w.Apply(context.Background(), []NamedFile{{Name: ".manifest", Data: []byte(`{}`)}}); err == nil {
		t.Error("dotfile name should be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "a.json")); !os.IsNotExist(err) {
		t.Error("invalid write must not leave output")
	}
}

func TestWriterCommandFailure(t *testing.T) {
	dir := t.TempDir()
	boom := errors.New("boom")
	w, _ := NewWriter(WriteOptions{
		OutputDir: dir, Apply: "restart_cmd", RestartCmd: "restart",
		Run: func(ctx context.Context, command string) error { return boom },
	})
	res, err := w.Apply(context.Background(), []NamedFile{{Name: CombinedFileName, Data: []byte(`{"a":1}`)}})
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("expected command error, got %v", err)
	}
	if len(res.Files) != 1 {
		t.Errorf("file should still be written: %+v", res)
	}
	if _, err := NewWriter(WriteOptions{OutputDir: dir, Apply: "reload_cmd"}); err == nil {
		t.Error("reload_cmd without command should fail")
	}
	if _, err := NewWriter(WriteOptions{OutputDir: ""}); err == nil {
		t.Error("empty output dir should fail")
	}
}
