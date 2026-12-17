package automatch

import (
	"net"
	"strings"
)

func splitHostPort(addr string) (string, string, error) {
	if strings.HasPrefix(addr, "[") {
		return net.SplitHostPort(addr)
	}
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		return addr, "", &net.AddrError{Err: "missing port", Addr: addr}
	}
	return strings.Trim(addr[:idx], "[]"), addr[idx+1:], nil
}
