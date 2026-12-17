package discover

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanFilesDirsAndComments(t *testing.T) {
	dir := t.TempDir()
	cfg := `{
		// v2ray JSONC comment
		"inbounds": [
			{"tag": "nas", "port": 50443},
			{"tag": "web", "port": "50444"}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(dir, "single.json")
	if err := os.WriteFile(single, []byte(`{"inbounds":[{"tag":"single","port":50500}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := Scan(Options{Files: []string{single}, Dirs: []string{dir}})
	if res.ByTag["nas"] != 50443 || res.ByTag["web"] != 50444 || res.ByTag["single"] != 50500 {
		t.Errorf("by tag: %v", res.ByTag)
	}
	if len(res.Files) != 2 {
		t.Errorf("files: %v", res.Files)
	}
}

func TestScanProcessDiscovery(t *testing.T) {
	root := t.TempDir()
	// fake /proc/<pid>/cmdline for a running xray with -config
	cfg := filepath.Join(root, "xray.json")
	if err := os.WriteFile(cfg, []byte(`{"inbounds":[{"tag":"proc-tag","port":60001}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(root, "proc")
	if err := os.MkdirAll(filepath.Join(procs, "123"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmdline := "/usr/bin/xray\x00-config\x00" + cfg + "\x00"
	if err := os.WriteFile(filepath.Join(procs, "123", "cmdline"), []byte(cmdline), 0o600); err != nil {
		t.Fatal(err)
	}
	old := ProcRoot
	ProcRoot = procs
	defer func() { ProcRoot = old }()

	res := Scan(Options{Processes: true})
	if res.ByTag["proc-tag"] != 60001 {
		t.Errorf("process discovery: %v", res)
	}
	res2 := Scan(Options{})
	if len(res2.ByTag) != 0 {
		t.Errorf("process discovery should be off by default: %v", res2)
	}
}
