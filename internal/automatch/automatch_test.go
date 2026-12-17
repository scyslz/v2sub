package automatch

import (
	"encoding/json"
	"testing"
)

func TestReconcileAndRemove(t *testing.T) {
	ps := NewPairSet()
	rules := []Rule{
		{Name: "openwrt-xray", Key: "k1", Enable: true, TargetPort: 10443, Status: "ok", PublicIP: "1.2.3.4", PublicPort: 17974},
		{Name: "ss-proxy", Key: "k2", Enable: true, TargetPort: 8338, Status: "ok", PublicIP: "1.2.3.4", PublicPort: 18173},
	}
	disc := ByPort{10443: "reality-vless"}
	ps.Reconcile(rules, disc)
	if len(ps.Active()) != 1 || ps.Pairs["openwrt-xray"].InboundTag != "reality-vless" {
		t.Fatalf("active: %+v", ps.Active())
	}
	if p := ps.Pairs["ss-proxy"]; p != nil && p.Matched {
		t.Errorf("unmatched rule should not be active: %+v", p)
	}
	// targetPort drifts: keep the pair, mark mismatch, do not delete.
	rules[0].TargetPort = 9999
	ps.Reconcile(rules, disc)
	if p := ps.Pairs["openwrt-xray"]; p == nil || p.Matched || p.Reason == "" {
		t.Errorf("drifted pair should be kept and marked: %+v", p)
	}
	// Manual removal is temporary: a still-matching port re-adds next refresh.
	if !ps.Remove("openwrt-xray") {
		t.Error("remove failed")
	}
	rules[0].TargetPort = 10443 // port matches again
	ps.Reconcile(rules, disc)
	if p := ps.Pairs["openwrt-xray"]; p == nil || !p.Matched {
		t.Errorf("removed pair should be re-added while port matches: %+v", p)
	}
}

func TestParseGatelyRules(t *testing.T) {
	raw := json.RawMessage(`[{"name":"x","key":"kk","enable":true,"targetPort":10443,"targetAddresses":["192.168.100.1"],"state":{"status":"ok","publicAddr":"117.174.16.248:17974"}}]`)
	rules, err := ParseGatelyRules(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].TargetPort != 10443 || rules[0].PublicPort != 17974 || rules[0].PublicIP != "117.174.16.248" {
		t.Fatalf("parsed: %+v", rules)
	}
}
