// Package discover reads v2ray/xray config files to find inbound ports, so the
// operator does not have to hand-fill the server port. It supports explicit
// config files/dirs and, as a fallback, discovering config paths from the
// command lines of running v2ray/xray processes. It never starts, stops or
// reloads any proxy process.
package discover

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProcRoot is the root of procfs used by process-based discovery. Tests point
// it at a fake tree. Set to "" to disable process discovery.
var ProcRoot = "/proc"

// Result is what was discovered.
type Result struct {
	// ByTag maps an inbound tag to its port.
	ByTag map[string]int
	// Ports lists all inbound ports found, in discovery order.
	Ports []int
	// Files lists the config files that were read successfully.
	Files []string
}

// Options controls a Scan.
type Options struct {
	Files []string // explicit config file paths
	Dirs  []string // directories scanned for *.json
	// Processes enables /proc scanning to find -config paths. Explicit
	// files/dirs are always read first.
	Processes bool
}

// Scan reads explicit files/dirs and optionally discovers config paths from
// running v2ray/xray process command lines. Unreadable/malformed files are
// skipped rather than fatal.
func Scan(opts Options) Result {
	res := Result{ByTag: map[string]int{}}
	seen := map[string]bool{}
	read := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		ports, err := readConfig(path)
		if err != nil || len(ports) == 0 {
			return
		}
		res.Files = append(res.Files, path)
		for _, in := range ports {
			p, err := in.Port.Int64()
			if err != nil || p < 1 || p > 65535 {
				continue
			}
			res.Ports = append(res.Ports, int(p))
			if in.Tag != "" {
				res.ByTag[in.Tag] = int(p)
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

// configsFromProcesses finds -config/-c/--config arguments in v2ray/xray
// process command lines via /proc.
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

// configArg extracts the value of -c / -config / --config, supporting both
// "-config file" and "-config=file" forms.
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

type inbound struct {
	Port json.Number `json:"port"`
	Tag  string      `json:"tag"`
}

func readConfig(path string) ([]inbound, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = stripJSONComments(b)
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var doc struct {
		Inbounds []inbound `json:"inbounds"`
	}
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc.Inbounds, nil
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
