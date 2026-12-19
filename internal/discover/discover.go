// Package discover reads v2ray/xray config files to find inbound ports and
// their client parameters, so v2sub can publish matching subscriptions without
// hand-written client blocks. It supports explicit config files/dirs and, as a
// fallback, discovering config paths from running v2ray/xray process command
// lines. It never starts, stops or reloads any proxy process.
package discover

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ProcRoot is the root of procfs used by process-based discovery. Tests point
// it at a fake tree. Set to "" to disable process discovery.
var ProcRoot = "/proc"

// Inbound is one server inbound discovered from a config file.
type Inbound struct {
	Tag       string `json:"tag"`
	Port      int    `json:"port"`
	Listen    string `json:"listen"`
	Protocol  string `json:"protocol"`
	UUID      string `json:"uuid,omitempty"`
	Password  string `json:"password,omitempty"`
	Method    string `json:"method,omitempty"` // shadowsocks cipher
	AlterID   int    `json:"alter_id,omitempty"`
	Network   string `json:"network,omitempty"`
	TLS       string `json:"tls,omitempty"` // "", "tls", "reality"
	SNI       string `json:"sni,omitempty"`
	PublicKey string `json:"public_key,omitempty"` // reality
	ShortID   string `json:"short_id,omitempty"`   // reality
	Flow      string `json:"flow,omitempty"`
	Path      string `json:"path,omitempty"` // ws path
	Config    string `json:"config,omitempty"`
}

// Result is what was discovered.
type Result struct {
	Inbounds []Inbound
	// ByPort maps a listen port to its inbound (first wins).
	ByPort map[int]Inbound
	// Files lists config files read successfully.
	Files []string
}

// Options controls a Scan.
type Options struct {
	Files     []string
	Dirs      []string
	Processes bool
}

// Scan reads explicit files/dirs and optionally discovers config paths from
// running v2ray/xray process command lines. Unreadable/malformed files are
// skipped rather than fatal.
func Scan(opts Options) Result {
	res := Result{ByPort: map[int]Inbound{}}
	seen := map[string]bool{}
	read := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		ins, err := readConfig(path)
		if err != nil || len(ins) == 0 {
			return
		}
		res.Files = append(res.Files, path)
		for _, in := range ins {
			if in.Port < 1 || in.Port > 65535 {
				continue
			}
			in.Config = path
			if in.Network == "" {
				in.Network = "tcp"
			}
			res.Inbounds = append(res.Inbounds, in)
			if _, ok := res.ByPort[in.Port]; !ok {
				res.ByPort[in.Port] = in
			}
		}
	}
	for _, f := range opts.Files {
		read(f)
	}
	for _, d := range opts.Dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
				continue
			}
			read(filepath.Join(d, e.Name()))
		}
	}
	if opts.Processes {
		for _, path := range configsFromProcesses() {
			read(path)
		}
	}
	return res
}

// configPaths returns, in deterministic order, the config files that Scan
// would read for the given options. Used by Fingerprint so change detection
// watches exactly the same set of paths as the actual scan.
func configPaths(opts Options) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	for _, f := range opts.Files {
		add(f)
	}
	for _, d := range opts.Dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
				continue
			}
			add(filepath.Join(d, e.Name()))
		}
	}
	if opts.Processes {
		for _, path := range configsFromProcesses() {
			add(path)
		}
	}
	sort.Strings(out)
	return out
}

// Fingerprint returns a hash of the contents of every config file the given
// options would scan. Missing or unreadable files contribute a marker to the
// hash, so deletion, creation and atomic replacement (rename over the path)
// all change the fingerprint. A file touched without a content change does not.
// The returned error is non-nil only when no path could be inspected at all;
// individual unreadable paths are part of the digest rather than an error, so
// a temporarily removed config is detected as a change.
func Fingerprint(opts Options) (string, error) {
	paths := configPaths(opts)
	h := sha256.New()
	for _, path := range paths {
		h.Write([]byte(path))
		h.Write([]byte{0})
		b, err := os.ReadFile(path)
		if err != nil {
			h.Write([]byte{0}) // missing/unreadable is a state worth detecting
			continue
		}
		h.Write(b)
		h.Write([]byte{0})
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("没有可检测的代理配置源")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func configsFromProcesses() []string {
	if ProcRoot == "" {
		return nil
	}
	var out []string
	entries, err := os.ReadDir(ProcRoot)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() || !isPID(e.Name()) {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(ProcRoot, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(cmdline), "\x00")
		bin := ""
		for _, a := range args {
			if a != "" {
				bin = filepath.Base(a)
				break
			}
		}
		if !isProxyBinary(bin) {
			continue
		}
		if p := configArg(args); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func configArg(args []string) string {
	for i, a := range args {
		for _, flag := range []string{"-c", "-config", "--config"} {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
			if strings.HasPrefix(a, flag+"=") {
				return strings.TrimPrefix(a, flag+"=")
			}
		}
	}
	return ""
}

func isProxyBinary(name string) bool {
	n := strings.ToLower(name)
	return n == "v2ray" || strings.HasPrefix(n, "v2ray-") || n == "xray" || strings.HasPrefix(n, "xray-")
}

func isPID(s string) bool {
	if s == "" {
		return false
	}
	_, err := strconv.Atoi(s)
	return err == nil
}

// raw structures for decoding v2ray/xray JSONC config.
type rawConfig struct {
	Inbounds []rawInbound `json:"inbounds"`
}
type rawInbound struct {
	Tag      string          `json:"tag"`
	Port     json.Number     `json:"port"`
	Listen   string          `json:"listen"`
	Protocol string          `json:"protocol"`
	Settings json.RawMessage `json:"settings"`
	Stream   json.RawMessage `json:"streamSettings"`
}
type rawSettings struct {
	Clients  []rawClient `json:"clients"`
	Password string      `json:"password"`
	Method   string      `json:"method"`
}
type rawClient struct {
	ID       string `json:"id"`
	Password string `json:"password"`
	AlterID  int    `json:"alterId"`
	Flow     string `json:"flow"`
}
type rawStream struct {
	Network    string `json:"network"`
	Security   string `json:"security"`
	WSSettings struct {
		Path string `json:"path"`
	} `json:"wsSettings"`
	TLSSettings struct {
		SNI string `json:"serverName"`
	} `json:"tlsSettings"`
	Reality struct {
		PublicKey   string   `json:"publicKey"`
		PrivateKey  string   `json:"privateKey"`
		ShortID     string   `json:"shortId"`
		ShortIDs    []string `json:"shortIds"`
		ServerNames []string `json:"serverNames"`
	} `json:"realitySettings"`
}

func readConfig(path string) ([]Inbound, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = stripJSONComments(b)
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var doc rawConfig
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	out := make([]Inbound, 0, len(doc.Inbounds))
	for _, ri := range doc.Inbounds {
		port, err := ri.Port.Int64()
		if err != nil {
			continue
		}
		in := Inbound{Tag: ri.Tag, Port: int(port), Listen: ri.Listen, Protocol: strings.ToLower(ri.Protocol)}
		var set rawSettings
		_ = json.Unmarshal(ri.Settings, &set)
		if len(set.Clients) > 0 {
			c := set.Clients[0]
			in.UUID = c.ID
			in.Password = c.Password
			in.AlterID = c.AlterID
			in.Flow = c.Flow
		}
		if in.Password == "" {
			in.Password = set.Password
		}
		in.Method = set.Method
		var st rawStream
		_ = json.Unmarshal(ri.Stream, &st)
		in.Network = st.Network
		in.TLS = st.Security
		in.Path = st.WSSettings.Path
		in.SNI = st.TLSSettings.SNI
		in.PublicKey = st.Reality.PublicKey
		in.ShortID = st.Reality.ShortID
		if in.ShortID == "" && len(st.Reality.ShortIDs) > 0 {
			in.ShortID = st.Reality.ShortIDs[0]
		}
		if in.PublicKey == "" && st.Reality.PrivateKey != "" {
			in.PublicKey = publicKeyFromPrivate(st.Reality.PrivateKey)
		}
		if in.SNI == "" && len(st.Reality.ServerNames) > 0 {
			in.SNI = st.Reality.ServerNames[0]
		}
		out = append(out, in)
	}
	return out, nil
}

// publicKeyFromPrivate derives the X25519 public key from a reality private
// key (base64url), matching `xray x25519 -i`.
func publicKeyFromPrivate(private string) string {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(private))
	if err != nil {
		return ""
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
}

// stripJSONComments removes // and /* */ comments while respecting quoted
// strings, so v2ray's JSONC config can be parsed by encoding/json.
func stripJSONComments(src []byte) []byte {
	out := make([]byte, 0, len(src))
	inString, escape := false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			out = append(out, c)
			if escape {
				escape = false
			} else if c == '\\' {
				escape = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i < len(src) {
				out = append(out, '\n')
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		out = append(out, c)
	}
	return out
}
