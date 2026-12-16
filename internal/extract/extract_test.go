package extract

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustDecode(t *testing.T, s string) any {
	t.Helper()
	v, err := DecodeJSON([]byte(s))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}

func TestParsePathValid(t *testing.T) {
	valid := []string{
		"a", "a.b.c", "a.b[0].c", "rules[*].state.publicAddr", "[0]", "[*]",
		"{name}.port", "ports.{name}", "{name}", "a[0][1].b", "rules[*]",
	}
	for _, p := range valid {
		if err := ValidatePath(p); err != nil {
			t.Errorf("expected %q valid, got %v", p, err)
		}
	}
}

func TestParsePathInvalid(t *testing.T) {
	invalid := []string{
		"", ".", "a.", ".a", "a..b", "a[", "a[x]", "a[-1]", "a[]", "a[0]b",
		"a]", "a.{other}", "a b", "a.\t", " [0]", "a[0", "{x}",
	}
	for _, p := range invalid {
		if err := ValidatePath(p); err == nil {
			t.Errorf("expected %q invalid, got nil", p)
		}
	}
}

func TestLookupDotAndIndex(t *testing.T) {
	root := mustDecode(t, `{
		"a": {"b": {"c": 1234}},
		"list": [{"p": 80}, {"p": 443}],
		"ports": {"nas": 5000, "nas2": "6000"},
		"v6": {"ip": "[2001:db8::1]:8443"}
	}`)
	cases := []struct {
		path, name string
		want       any
		ok         bool
	}{
		{"a.b.c", "", "1234", true},
		{"list[1].p", "", "443", true},
		{"list[9].p", "", nil, false},
		{"list.p", "", nil, false},
		{"ports.{name}", "nas", "5000", true},
		{"ports.{name}", "nas2", "6000", true},
		{"ports.{name}", "missing", nil, false},
		{"v6.ip", "", "[2001:db8::1]:8443", true},
	}
	for _, c := range cases {
		got, ok := Lookup(root, c.path, c.name)
		if ok != c.ok {
			t.Errorf("%s: ok=%v want %v", c.path, ok, c.ok)
			continue
		}
		if ok {
			if n, isNum := got.(json.Number); isNum {
				if n.String() != c.want {
					t.Errorf("%s: got %v want %v", c.path, n, c.want)
				}
			} else if got != c.want {
				t.Errorf("%s: got %v want %v", c.path, got, c.want)
			}
		}
	}
}

func TestLookupWildcard(t *testing.T) {
	root := mustDecode(t, `{"a":[{"x":1},{"x":2},{"x":3}]}`)
	all, err := LookupAll(root, "a[*].x", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("want 3, got %d", len(all))
	}
	v, ok := Lookup(root, "a[*].x", "")
	if !ok || v.(json.Number).String() != "1" {
		t.Fatalf("first wildcard value want 1, got %v ok=%v", v, ok)
	}
}

func TestParsePortValue(t *testing.T) {
	good := []struct {
		in   any
		port int
		host string
	}{
		{json.Number("45678"), 45678, ""},
		{"45678", 45678, ""},
		{float64(443), 443, ""},
		{80, 80, ""},
		{"203.0.113.10:45678", 45678, "203.0.113.10"},
		{"[2001:db8::1]:8443", 8443, "2001:db8::1"},
		{"  192.168.1.2:5000  ", 5000, "192.168.1.2"},
		{int64(1), 1, ""},
		{"65535", 65535, ""},
	}
	for _, c := range good {
		port, host, err := ParsePortValue(c.in)
		if err != nil {
			t.Errorf("%v: unexpected err %v", c.in, err)
			continue
		}
		if port != c.port || host != c.host {
			t.Errorf("%v: got (%d,%q) want (%d,%q)", c.in, port, host, c.port, c.host)
		}
	}
	bad := []any{
		json.Number("0"), json.Number("65536"), json.Number("-1"), json.Number("12.5"),
		"", "0", "70000", "abc", "1.2.3.4:", ":80", "1.2.3.4:abc", "1.2.3.4:0",
		"2001:db8::1", "[2001:db8::1]", "[2001:db8::1]:", "[2001:db8::1]:99999",
		"1.2.3.4:80:90", true, nil, json.Number("1e3"),
	}
	for _, in := range bad {
		if port, host, err := ParsePortValue(in); err == nil {
			t.Errorf("%v: expected error, got port=%d host=%q", in, port, host)
		}
	}
}

const gatelySample = `[
  {"key":"s-abc123","name":"nas","group":"","enable":true,"protocol":"tcp","localPort":50443,
   "state":{"status":"ok","publicAddr":"203.0.113.10:45678","localAddr":"192.168.1.2:50443"}},
  {"key":"s-def456","name":"web","enable":true,
   "state":{"status":"ok","publicAddr":"203.0.113.10:45679"}},
  {"key":"s-dis","name":"disabled","enable":false,
   "state":{"status":"ok","publicAddr":"203.0.113.10:45680"}},
  {"key":"s-pend","name":"pending","enable":true,
   "state":{"status":"pending","publicAddr":""}},
  {"key":"s-empty","name":"empty","enable":true,
   "state":{"status":"ok","publicAddr":""}},
  {"key":"s-bad","name":"badport","enable":true,
   "state":{"status":"ok","publicAddr":"203.0.113.10:99999"}},
  {"key":"s-dup","name":"nas","enable":true,
   "state":{"status":"ok","publicAddr":"203.0.113.10:1111"}}
]`

func gatelySpec() Spec {
	return Spec{
		Selector: "[*]", NameField: "name", ValueField: "state.publicAddr",
		StatusField: "state.status", StatusOK: "ok", EnabledField: "enable", IPField: "state.publicAddr",
	}
}

func TestResolveGatelySelector(t *testing.T) {
	root := mustDecode(t, gatelySample)
	res, err := Resolve(root, gatelySpec(), "web", "gately")
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if res.Port != 45679 || res.IP != "203.0.113.10" || res.Key != "s-def456" {
		t.Fatalf("got %+v", res)
	}
	// Prefer first match and warn on duplicates.
	res, err = Resolve(root, gatelySpec(), "nas", "gately")
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if res.Port != 45678 {
		t.Fatalf("want first match 45678, got %d", res.Port)
	}
	if !strings.Contains(res.Warning, "首次匹配") {
		t.Fatalf("want duplicate warning, got %q", res.Warning)
	}
	// IPField takes only the host part.
	if res.IP != "203.0.113.10" {
		t.Fatalf("want host-only ip, got %q", res.IP)
	}
}

func TestResolveErrors(t *testing.T) {
	root := mustDecode(t, gatelySample)
	cases := []struct {
		name string
		kind ErrorKind
	}{
		{"missing", KindNotFound},
		{"disabled", KindUnavailable},
		{"pending", KindUnavailable},
		{"empty", KindUnavailable},
		{"badport", KindInvalid},
	}
	for _, c := range cases {
		_, err := Resolve(root, gatelySpec(), c.name, "gately")
		if err == nil {
			t.Errorf("%s: expected error", c.name)
			continue
		}
		if KindOf(err) != c.kind {
			t.Errorf("%s: kind=%d want %d (%v)", c.name, KindOf(err), c.kind, err)
		}
		for _, want := range []string{"gately", c.name} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q should mention %q", c.name, err, want)
			}
		}
	}
}

func TestResolvePathMode(t *testing.T) {
	root := mustDecode(t, `{"ports":{"nas":45678,"str":"1234","pair":"198.51.100.1:7777"},"rules":[{"name":"a","port":1111}]}`)
	cases := []struct {
		spec Spec
		name string
		port int
		ip   string
		kind ErrorKind
	}{
		{Spec{Path: "ports.{name}"}, "nas", 45678, "", 0},
		{Spec{Path: "ports.{name}"}, "str", 1234, "", 0},
		{Spec{Path: "ports.{name}"}, "pair", 7777, "198.51.100.1", 0},
		{Spec{Path: "rules[0].port"}, "x", 1111, "", 0},
		{Spec{Path: "ports.{name}"}, "nope", 0, "", KindNotFound},
		{Spec{Path: "ports.nas"}, "nas", 45678, "", 0},
		{Spec{Path: "rules[*].port"}, "x", 1111, "", 0},
	}
	for _, c := range cases {
		res, err := Resolve(root, c.spec, c.name, "p")
		if c.kind == 0 {
			if err != nil {
				t.Errorf("%+v/%s: unexpected %v", c.spec, c.name, err)
				continue
			}
			if res.Port != c.port || res.IP != c.ip {
				t.Errorf("%+v/%s: got %+v", c.spec, c.name, res)
			}
		} else if KindOf(err) != c.kind {
			t.Errorf("%+v/%s: kind=%d want %d err=%v", c.spec, c.name, KindOf(err), c.kind, err)
		}
	}
	// Selector that is not an array.
	_, err := Resolve(mustDecode(t, `{"a":1}`), Spec{Selector: "a[*]", NameField: "name", ValueField: "port"}, "x", "p")
	if KindOf(err) != KindNotFound {
		t.Errorf("non-array selector: want NotFound, got %v", err)
	}
	// status mismatch with no enabled_field works too.
	_, err = Resolve(root, Spec{Path: "ports.nas"}, "", "p")
	if err != nil {
		t.Errorf("name-less path should still resolve: %v", err)
	}
}
