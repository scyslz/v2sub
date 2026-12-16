// Package extract implements the JSON path syntax and dynamic port extraction.
//
// Path syntax: dot separated keys (`a.b.c`), array index (`a.b[0].c`),
// wildcard array (`[*]`) and the `{name}` placeholder used as an object key.
package extract

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type segKind int

const (
	segKey segKind = iota
	segIndex
	segWildcard
)

type segment struct {
	kind        segKind
	key         string
	placeholder bool
	index       int
}

// ParsePath parses and validates a path expression.
func ParsePath(path string) ([]segment, error) {
	if path == "" {
		return nil, fmt.Errorf("路径为空")
	}
	var segs []segment
	i := 0
	n := len(path)
	expectSeg := true // at start or right after a dot
	for i < n {
		c := path[i]
		switch {
		case c == '.':
			if expectSeg {
				return nil, fmt.Errorf("路径 %q 语法错误：第 %d 个字符处出现意外的 '.'", path, i+1)
			}
			expectSeg = true
			i++
			if i >= n {
				return nil, fmt.Errorf("路径 %q 语法错误：不能以 '.' 结尾", path)
			}
		case c == '[':
			end := strings.IndexByte(path[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("路径 %q 语法错误：'[' 未闭合", path)
			}
			inner := path[i+1 : i+end]
			if inner == "*" {
				segs = append(segs, segment{kind: segWildcard})
			} else {
				idx, err := strconv.Atoi(inner)
				if err != nil || idx < 0 || strings.HasPrefix(inner, "+") {
					return nil, fmt.Errorf("路径 %q 语法错误：无效的数组下标 %q", path, inner)
				}
				segs = append(segs, segment{kind: segIndex, index: idx})
			}
			expectSeg = false
			i += end + 1
			// After a bracket only another bracket, a dot or end is allowed.
			if i < n && path[i] != '[' && path[i] != '.' {
				return nil, fmt.Errorf("路径 %q 语法错误：第 %d 个字符 %q 处缺少 '.'", path, i+1, path[i])
			}
		default:
			start := i
			for i < n && path[i] != '.' && path[i] != '[' {
				if path[i] == ']' {
					return nil, fmt.Errorf("路径 %q 语法错误：第 %d 个字符处出现意外的 ']'", path, i+1)
				}
				i++
			}
			key := path[start:i]
			if key == "" {
				return nil, fmt.Errorf("路径 %q 语法错误：第 %d 个字符处的键为空", path, start+1)
			}
			if strings.ContainsAny(key, " \t\r\n[\"']") {
				return nil, fmt.Errorf("路径 %q 语法错误：键 %q 含非法字符", path, key)
			}
			seg := segment{kind: segKey, key: key}
			if key == "{name}" {
				seg.placeholder = true
			} else if strings.ContainsAny(key, "{}") {
				return nil, fmt.Errorf("路径 %q 语法错误：不支持的占位符 %q（只支持 {name}）", path, key)
			}
			segs = append(segs, seg)
			expectSeg = false
			if i < n && path[i] == '.' {
				// consume the dot in the next iteration
			}
		}
	}
	if expectSeg || len(segs) == 0 {
		return nil, fmt.Errorf("路径 %q 语法错误：路径不完整", path)
	}
	return segs, nil
}

// ValidatePath reports whether path is a syntactically valid path expression.
func ValidatePath(path string) error {
	_, err := ParsePath(path)
	return err
}

func eval(root any, segs []segment, name string) []any {
	nodes := []any{root}
	for _, seg := range segs {
		next := []any{}
		for _, node := range nodes {
			switch seg.kind {
			case segKey:
				m, ok := node.(map[string]any)
				if !ok {
					continue
				}
				key := seg.key
				if seg.placeholder {
					key = name
				}
				if v, ok := m[key]; ok && v != nil {
					next = append(next, v)
				}
			case segIndex:
				arr, ok := node.([]any)
				if !ok || seg.index < 0 || seg.index >= len(arr) {
					continue
				}
				if v := arr[seg.index]; v != nil {
					next = append(next, v)
				}
			case segWildcard:
				arr, ok := node.([]any)
				if !ok {
					continue
				}
				for _, v := range arr {
					if v != nil {
						next = append(next, v)
					}
				}
			}
		}
		nodes = next
		if len(nodes) == 0 {
			break
		}
	}
	return nodes
}

// Lookup evaluates a path with `{name}` replaced by name and returns the first
// non-nil value together with whether it was found.
func Lookup(root any, path, name string) (any, bool) {
	segs, err := ParsePath(path)
	if err != nil {
		return nil, false
	}
	nodes := eval(root, segs, name)
	if len(nodes) == 0 {
		return nil, false
	}
	return nodes[0], true
}

// LookupAll evaluates a path and returns every matched value.
func LookupAll(root any, path, name string) ([]any, error) {
	segs, err := ParsePath(path)
	if err != nil {
		return nil, err
	}
	return eval(root, segs, name), nil
}

// DecodeJSON decodes JSON preserving integer precision (json.Number).
func DecodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// ParsePortValue parses a raw extracted value into a TCP/UDP port (1-65535)
// and, when present, the host part of an `IP:port` / `[IPv6]:port` value.
//
// Accepted forms:
//   - JSON number or numeric string: the number itself
//   - "IP:port" or "[IPv6]:port": the port after the last ':'
func ParsePortValue(v any) (port int, host string, err error) {
	switch t := v.(type) {
	case json.Number:
		return portFromNumberString(t.String(), true)
	case float64:
		if t != math.Trunc(t) || math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, "", fmt.Errorf("取值 %v 不是整数端口", t)
		}
		return checkPort(int(t))
	case int:
		return checkPort(t)
	case int64:
		if t < 1 || t > 65535 {
			return 0, "", fmt.Errorf("端口 %d 超出范围 1-65535", t)
		}
		return int(t), "", nil
	case string:
		return parsePortString(t)
	default:
		return 0, "", fmt.Errorf("取值类型不支持（%T），需要数字或 \"IP:端口\" 字符串", v)
	}
}

func portFromNumberString(s string, _ bool) (int, string, error) {
	// Reject fractional or exponent forms: a port must be a plain integer.
	if strings.ContainsAny(s, ".eE") || strings.HasPrefix(s, "+") {
		return 0, "", fmt.Errorf("取值 %q 不是合法端口（需要 1-65535 的整数）", s)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("取值 %q 不是合法端口", s)
	}
	if n < 1 || n > 65535 {
		return 0, "", fmt.Errorf("端口 %d 超出范围 1-65535", n)
	}
	return int(n), "", nil
}

func checkPort(n int) (int, string, error) {
	if n < 1 || n > 65535 {
		return 0, "", fmt.Errorf("端口 %d 超出范围 1-65535", n)
	}
	return n, "", nil
}

// parsePortString parses a string value: a bare number, "IP:port" or "[IPv6]:port".
func parsePortString(raw string) (int, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, "", fmt.Errorf("取值为空")
	}
	if isAllDigits(s) {
		return portFromNumberString(s, true)
	}
	// [IPv6]:port
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 || end+2 > len(s) || s[end+1] != ':' {
			return 0, "", fmt.Errorf("取值 %q 不是合法的 [IPv6]:端口 形式", raw)
		}
		host := s[1:end]
		portStr := s[end+2:]
		if host == "" || strings.ContainsAny(host, "[]") {
			return 0, "", fmt.Errorf("取值 %q 的主机部分非法", raw)
		}
		port, _, err := portFromNumberString(portStr, true)
		if err != nil {
			return 0, "", fmt.Errorf("取值 %q 的端口非法: %w", raw, err)
		}
		return port, host, nil
	}
	// IPv4:port (or hostname:port); exactly one ':' expected.
	if strings.Count(s, ":") != 1 {
		return 0, "", fmt.Errorf("取值 %q 不是合法的 IP:端口 形式", raw)
	}
	host, portStr, _ := strings.Cut(s, ":")
	if host == "" || portStr == "" {
		return 0, "", fmt.Errorf("取值 %q 不是合法的 IP:端口 形式", raw)
	}
	if !isAllDigits(portStr) {
		return 0, "", fmt.Errorf("取值 %q 的端口 %q 不是数字", raw, portStr)
	}
	port, _, err := portFromNumberString(portStr, true)
	if err != nil {
		return 0, "", fmt.Errorf("取值 %q 的端口非法: %w", raw, err)
	}
	return port, host, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
