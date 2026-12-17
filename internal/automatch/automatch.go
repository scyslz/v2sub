// Package automatch pairs Gately STUN rules with locally discovered v2ray/xray
// server inbounds by targetPort. Pairings are persisted so the panel can show
// which subscriptions are matched, which drifted (mismatch/STUN off), and let
// the operator remove stale ones manually.
package automatch

// Rule is the subset of a Gately STUN rule needed for matching.
type Rule struct {
	Name       string
	Key        string
	Enable     bool
	TargetPort int
	TargetIP   string
	Status     string
	PublicIP   string
	PublicPort int
}

// Pair is a persisted rule↔inbound pairing.
type Pair struct {
	RuleName   string `json:"rule_name"`
	RuleKey    string `json:"rule_key,omitempty"`
	InboundTag string `json:"inbound_tag"`
	TargetPort int    `json:"target_port"`
	PublicAddr string `json:"public_addr,omitempty"`
	UUID       string `json:"uuid,omitempty"` // subscription UUID for this pair
	Matched    bool   `json:"matched"`
	Removed    bool   `json:"removed,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// PairSet holds all remembered pairings keyed by rule name.
type PairSet struct {
	Pairs map[string]*Pair `json:"pairs"`
}

// NewPairSet returns an empty set.
func NewPairSet() *PairSet { return &PairSet{Pairs: map[string]*Pair{}} }

// ByPort indexes discovered inbound tags by their listen port.
type ByPort map[int]string

// Reconcile updates the pair set from the current rules and discovered ports.
// New matches are added automatically. Existing pairs that no longer match are
// kept but marked Matched=false with a reason; they are never auto-removed.
// Manually removed pairs stay removed.
func (ps *PairSet) Reconcile(rules []Rule, discovered ByPort) {
	if ps.Pairs == nil {
		ps.Pairs = map[string]*Pair{}
	}
	seen := map[string]bool{}
	for _, r := range rules {
		seen[r.Name] = true
		tag, ok := discovered[r.TargetPort]
		matched := r.Enable && ok && r.Status == "ok" && r.PublicPort > 0
		if matched {
			p := ps.Pairs[r.Name]
			if p != nil && p.Removed {
				continue // operator removed it; do not auto re-add
			}
			if p == nil {
				p = &Pair{RuleName: r.Name}
				ps.Pairs[r.Name] = p
			}
			p.RuleKey = r.Key
			p.InboundTag = tag
			p.TargetPort = r.TargetPort
			p.PublicAddr = joinAddr(r.PublicIP, r.PublicPort)
			p.Matched = true
			p.Reason = ""
			continue
		}
		// Not currently usable: keep the last known pair but mark drift.
		if p := ps.Pairs[r.Name]; p != nil && !p.Removed {
			p.Matched = false
			switch {
			case !r.Enable:
				p.Reason = "STUN 规则已停用"
			case !ok:
				p.Reason = "targetPort 无匹配的 v2ray/xray 监听端口"
			case r.Status != "ok":
				p.Reason = "STUN 状态非 ok"
			default:
				p.Reason = "公网映射不可用"
			}
		}
	}
	// Rules that disappeared entirely: mark their pairs stale, keep them.
	for name, p := range ps.Pairs {
		if !seen[name] && !p.Removed && p.Matched {
			p.Matched = false
			p.Reason = "Gately 规则已不存在"
		}
	}
}

// Remove marks a pair as manually removed (kept for audit).
func (ps *PairSet) Remove(name string) bool {
	if p, ok := ps.Pairs[name]; ok {
		p.Removed = true
		p.Matched = false
		return true
	}
	return false
}

// Active returns matched, non-removed pairs.
func (ps *PairSet) Active() []*Pair {
	var out []*Pair
	for _, p := range ps.Pairs {
		if p.Matched && !p.Removed {
			out = append(out, p)
		}
	}
	return out
}

func joinAddr(ip string, port int) string {
	if ip == "" {
		return ""
	}
	return ip + ":" + itoa(port)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
