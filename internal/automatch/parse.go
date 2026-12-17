package automatch

import (
	"encoding/json"
	"strconv"
)

// ParseGatelyRules decodes the Gately GET /api/stun/rules response into Rule
// values. It tolerates the response being a bare array or an object with a
// "rules" array (the local config file uses the latter).
func ParseGatelyRules(raw json.RawMessage) ([]Rule, error) {
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		var obj struct {
			Rules []json.RawMessage `json:"rules"`
		}
		if err2 := json.Unmarshal(raw, &obj); err2 != nil {
			return nil, err2
		}
		arr = obj.Rules
	}
	out := make([]Rule, 0, len(arr))
	for _, item := range arr {
		var r struct {
			Name            string   `json:"name"`
			Key             string   `json:"key"`
			Enable          bool     `json:"enable"`
			TargetPort      any      `json:"targetPort"`
			TargetAddresses []string `json:"targetAddresses"`
			State           struct {
				Status     string `json:"status"`
				PublicAddr string `json:"publicAddr"`
			} `json:"state"`
		}
		if err := json.Unmarshal(item, &r); err != nil {
			continue
		}
		port := toInt(r.TargetPort)
		ip := ""
		if len(r.TargetAddresses) > 0 {
			ip = r.TargetAddresses[0]
		}
		pubIP, pubPort := splitAddr(r.State.PublicAddr)
		out = append(out, Rule{
			Name: r.Name, Key: r.Key, Enable: r.Enable,
			TargetPort: port, TargetIP: ip, Status: r.State.Status,
			PublicIP: pubIP, PublicPort: pubPort,
		})
	}
	return out, nil
}

func toInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(t)
		return n
	}
	return 0
}

func splitAddr(addr string) (string, int) {
	if addr == "" {
		return "", 0
	}
	host, portStr, err := splitHostPort(addr)
	if err != nil {
		return addr, 0
	}
	n, _ := strconv.Atoi(portStr)
	return host, n
}
