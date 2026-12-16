package extract

import (
	"errors"
	"fmt"
	"strings"
)

// ErrorKind classifies extraction failures so callers can map them to HTTP
// statuses and status metadata.
type ErrorKind int

const (
	// KindNotFound means the subscription/rule does not exist in the payload.
	KindNotFound ErrorKind = iota + 1
	// KindUnavailable means the rule exists but is currently not usable
	// (disabled, status not ok, empty value).
	KindUnavailable
	// KindInvalid means the matched value could not be parsed as a port.
	KindInvalid
)

// Error is a typed extraction error.
type Error struct {
	Kind     ErrorKind
	Provider string
	Name     string
	Path     string
	Msg      string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("提取端口失败")
	if e.Provider != "" {
		fmt.Fprintf(&b, " [provider=%s]", e.Provider)
	}
	if e.Name != "" {
		fmt.Fprintf(&b, " [name=%s]", e.Name)
	}
	if e.Path != "" {
		fmt.Fprintf(&b, " [path=%s]", e.Path)
	}
	b.WriteString(": ")
	b.WriteString(e.Msg)
	return b.String()
}

// KindOf returns the ErrorKind of err, or 0 if err is not an *Error.
func KindOf(err error) ErrorKind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

// Spec describes how to extract the dynamic port for one subscription.
type Spec struct {
	Path         string
	Selector     string
	NameField    string
	ValueField   string
	StatusField  string
	StatusOK     string
	EnabledField string
	IPField      string
}

// Result is the outcome of a successful extraction.
type Result struct {
	Port    int
	IP      string
	Key     string
	Warning string
}

// Resolve extracts the port (and optional IP / key) for name from root.
func Resolve(root any, spec Spec, name, provider string) (Result, error) {
	var res Result
	if strings.TrimSpace(spec.Path) != "" {
		v, ok := Lookup(root, spec.Path, name)
		if !ok {
			return res, &Error{Kind: KindNotFound, Provider: provider, Name: name, Path: spec.Path, Msg: "路径不存在或值为 null"}
		}
		port, host, err := ParsePortValue(v)
		if err != nil {
			return res, &Error{Kind: KindInvalid, Provider: provider, Name: name, Path: spec.Path, Msg: err.Error()}
		}
		res.Port = port
		res.IP = host
		return res, nil
	}

	// Selector mode.
	segs, err := ParsePath(spec.Selector)
	if err != nil {
		return res, &Error{Kind: KindInvalid, Provider: provider, Name: name, Path: spec.Selector, Msg: err.Error()}
	}
	arrVal, ok := lookupArray(root, segs, name)
	if !ok {
		return res, &Error{Kind: KindNotFound, Provider: provider, Name: name, Path: spec.Selector, Msg: "选择器未指向数组"}
	}
	matches := 0
	var matched map[string]any
	for _, item := range arrVal {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		nv, ok := Lookup(m, spec.NameField, name)
		if !ok {
			continue
		}
		ns, ok := asScalarString(nv)
		if !ok || ns != name {
			continue
		}
		matches++
		if matched == nil {
			matched = m
		}
	}
	if matched == nil {
		return res, &Error{Kind: KindNotFound, Provider: provider, Name: name, Path: spec.Selector, Msg: fmt.Sprintf("未找到 %s == %q 的元素", spec.NameField, name)}
	}
	if matches > 1 {
		res.Warning = fmt.Sprintf("存在 %d 条 %s == %q 的记录，按首次匹配处理", matches, spec.NameField, name)
	}

	if spec.EnabledField != "" {
		ev, ok := Lookup(matched, spec.EnabledField, name)
		if !ok {
			return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.EnabledField, Msg: "缺少启用状态字段"}
		}
		eb, ok := asBool(ev)
		if !ok || !eb {
			return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.EnabledField, Msg: "规则未启用"}
		}
	}
	if spec.StatusField != "" {
		sv, ok := Lookup(matched, spec.StatusField, name)
		if !ok {
			return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.StatusField, Msg: "缺少状态字段"}
		}
		ss, ok := asScalarString(sv)
		if !ok || ss != spec.StatusOK {
			got := fmt.Sprint(sv)
			if ok {
				got = ss
			}
			return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.StatusField, Msg: fmt.Sprintf("状态为 %q，非 %q", got, spec.StatusOK)}
		}
	}

	vv, ok := Lookup(matched, spec.ValueField, name)
	if !ok {
		return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.ValueField, Msg: "取值字段不存在或为空"}
	}
	if sv, ok := vv.(string); ok && strings.TrimSpace(sv) == "" {
		return res, &Error{Kind: KindUnavailable, Provider: provider, Name: name, Path: spec.ValueField, Msg: "取值字段为空字符串"}
	}
	port, host, err := ParsePortValue(vv)
	if err != nil {
		return res, &Error{Kind: KindInvalid, Provider: provider, Name: name, Path: spec.ValueField, Msg: err.Error()}
	}
	res.Port = port
	res.IP = host

	if spec.IPField != "" {
		if iv, ok := Lookup(matched, spec.IPField, name); ok {
			if is, ok := asScalarString(iv); ok && strings.TrimSpace(is) != "" {
				is = strings.TrimSpace(is)
				// Accept either a bare host or "IP:port"/"[IPv6]:port" and keep the host part.
				if _, h, err := ParsePortValue(is); err == nil && h != "" {
					res.IP = h
				} else if !strings.Contains(is, ":") || strings.HasPrefix(is, "[") {
					// Bare IPv6 without brackets is accepted as-is only if it is not empty.
					res.IP = strings.Trim(is, "[]")
				} else {
					return res, &Error{Kind: KindInvalid, Provider: provider, Name: name, Path: spec.IPField, Msg: fmt.Sprintf("取值 %q 不是合法的 IP", is)}
				}
			}
		}
	}
	if kv, ok := matched["key"]; ok {
		if ks, ok := asScalarString(kv); ok {
			res.Key = ks
		}
	}
	return res, nil
}

// lookupArray finds the array selected by segs; a trailing [*] is allowed and
// selects the array itself.
func lookupArray(root any, segs []segment, name string) ([]any, bool) {
	if len(segs) == 0 {
		return nil, false
	}
	last := segs[len(segs)-1]
	if last.kind == segWildcard {
		nodes := eval(root, segs[:len(segs)-1], name)
		for _, n := range nodes {
			if arr, ok := n.([]any); ok {
				return arr, true
			}
		}
		return nil, false
	}
	nodes := eval(root, segs, name)
	for _, n := range nodes {
		if arr, ok := n.([]any); ok {
			return arr, true
		}
	}
	return nil, false
}

func asScalarString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		if t {
			return "true", true
		}
		return "false", true
	}
	if n, ok := v.(interface{ String() string }); ok {
		return n.String(), true
	}
	return "", false
}

func asBool(v any) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "1", "yes":
			return true, true
		case "false", "0", "no":
			return false, true
		}
	}
	return false, false
}
