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
			{"tag": "nas", "port": 50443, "protocol": "vless", "settings": {"clients":[{"id":"u1"}]}, "streamSettings": {"security":"reality","realitySettings":{"publicKey":"pk","shortId":"sid","serverNames":["sni.example"]}}},
			{"tag": "web", "port": "50444", "protocol": "shadowsocks", "settings": {"password":"pw","method":"chacha20-ietf-poly1305"}}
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
	if res.ByPort[50443].Tag != "nas" || res.ByPort[50444].Tag != "web" || res.ByPort[50500].Tag != "single" {
		t.Errorf("by port: %v", res.ByPort)
	}
	if res.ByPort[50443].PublicKey != "pk" || res.ByPort[50443].ShortID != "sid" || res.ByPort[50443].SNI != "sni.example" {
		t.Errorf("reality params: %+v", res.ByPort[50443])
	}
	if res.ByPort[50444].Password != "pw" || res.ByPort[50444].Method != "chacha20-ietf-poly1305" {
		t.Errorf("shadowsocks params: %+v", res.ByPort[50444])
	}
	if len(res.Files) != 2 {
		t.Errorf("files: %v", res.Files)
	}
}

func TestRealityPublicKeyDerivation(t *testing.T) {
	dir := t.TempDir()
	cfg := `{"inbounds":[{"tag":"rv","port":443,"protocol":"vless","streamSettings":{"security":"reality","realitySettings":{"privateKey":"2OsrdHNt_hA8OtzRJ4eyWKMk5SHHT5Wky-IVSvbR2kM","shortIds":[""],"serverNames":["www.microsoft.com"]}}}]}`
	if err := os.WriteFile(filepath.Join(dir, "c.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res := Scan(Options{Files: []string{filepath.Join(dir, "c.json")}})
	in := res.ByPort[443]
	if in.PublicKey != "y3dfNeeXgs_qSqxuC-JyuDSkLyi4T8-kJ4jqf1vw5Bk" {
		t.Errorf("derived publicKey: %q", in.PublicKey)
	}
	if in.SNI != "www.microsoft.com" {
		t.Errorf("sni: %q", in.SNI)
	}
}

func TestScanProcessDiscovery(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "xray.json")
	if err := os.WriteFile(cfg, []byte(`{"inbounds":[{"tag":"proc-tag","port":60001}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(root, "proc")
	if err := os.MkdirAll(filepath.Join(procs, "123"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmdline := "/usr/bin/xray\x00-c\x00" + cfg + "\x00"
	if err := os.WriteFile(filepath.Join(procs, "123", "cmdline"), []byte(cmdline), 0o600); err != nil {
		t.Fatal(err)
	}
	old := ProcRoot
	ProcRoot = procs
	defer func() { ProcRoot = old }()

	res := Scan(Options{Processes: true})
	if res.ByPort[60001].Tag != "proc-tag" {
		t.Errorf("process discovery: %v", res)
	}
	res2 := Scan(Options{})
	if len(res2.Inbounds) != 0 {
		t.Errorf("process discovery should be off by default: %v", res2)
	}
}
