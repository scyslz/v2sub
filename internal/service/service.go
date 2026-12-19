// Package service runs the auto-match state machine: fetch Gately rules,
// discover local v2ray/xray inbounds, pair by targetPort, publish subscriptions
// and write a v2ray server config. It never operates proxy processes.
package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"v2sub/internal/automatch"
	"v2sub/internal/config"
	"v2sub/internal/discover"
	"v2sub/internal/provider"
	"v2sub/internal/sharelink"
	"v2sub/internal/v2ray"
)

const (
	ErrKindUnavailable  = "unavailable"
	ErrKindProviderDown = "provider_no_data"
)

type SubState struct {
	Name        string          `json:"name"`
	Provider    string          `json:"provider"`
	Available   bool            `json:"available"`
	Port        int             `json:"port,omitempty"`
	IP          string          `json:"ip,omitempty"`
	Key         string          `json:"key,omitempty"`
	Version     int64           `json:"version"`
	ContentHash string          `json:"content_hash,omitempty"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Stale       bool            `json:"stale"`
	Error       string          `json:"error,omitempty"`
	ErrorKind   string          `json:"error_kind,omitempty"`
	Format      string          `json:"format"`
	UUID        string          `json:"uuid,omitempty"`
	Node        *sharelink.Node `json:"-"`
	Link        string          `json:"-"`
}

type ProviderStatus struct {
	Name          string     `json:"name"`
	URL           string     `json:"url"`
	HasData       bool       `json:"has_data"`
	FetchedAt     *time.Time `json:"fetched_at,omitempty"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	StatusCode    int        `json:"last_status_code,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	AuthError     bool       `json:"auth_error"`
	Stale         bool       `json:"stale"`
	NextRefreshAt time.Time  `json:"next_refresh_at"`
}

type ApplyStatus struct {
	Mode        string     `json:"mode"`
	OutputDir   string     `json:"output_dir"`
	Files       []string   `json:"files,omitempty"`
	AppliedAt   *time.Time `json:"applied_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	UpToDate    bool       `json:"up_to_date"`
	LastAttempt *time.Time `json:"last_attempt_at,omitempty"`
}

type Health struct {
	Status           string      `json:"status"`
	LastRefreshAt    time.Time   `json:"last_refresh_at"`
	LastError        string      `json:"last_refresh_error,omitempty"`
	StaleCount       int         `json:"stale_providers"`
	AvailableSubs    int         `json:"available_subscriptions"`
	TotalSubs        int         `json:"total_subscriptions"`
	V2Ray            ApplyStatus `json:"v2ray"`
	ConfigReloadedAt time.Time   `json:"config_reloaded_at,omitempty"`
	ConfigReloadErr  string      `json:"config_reload_error,omitempty"`
}

type AutoPairInfo struct {
	RuleName   string `json:"rule_name"`
	InboundTag string `json:"inbound_tag"`
	TargetPort int    `json:"target_port"`
	PublicAddr string `json:"public_addr,omitempty"`
	UUID       string `json:"uuid,omitempty"`
	Matched    bool   `json:"matched"`
	Removed    bool   `json:"removed,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type Service struct {
	cfg      *config.Config
	log      *slog.Logger
	provider *provider.Provider
	tmpl     *v2ray.Template
	writer   *v2ray.Writer

	refreshMu      sync.Mutex
	mu             sync.RWMutex
	subs           map[string]*SubState
	subOrder       []string
	lastRefresh    time.Time
	lastRefreshErr string
	apply          ApplyStatus
	lastOutputHash string
	pairs          *automatch.PairSet
	discovered     discover.Result
	allUUID        string
	statePath      string
	now            func() time.Time
	pending        []v2ray.Mapping

	configFP         string
	configReloadedAt time.Time
	configReloadErr  string
}

type persistedProvider struct {
	Data        json.RawMessage `json:"data,omitempty"`
	FetchedAt   time.Time       `json:"fetched_at,omitempty"`
	LastAttempt time.Time       `json:"last_attempt,omitempty"`
	StatusCode  int             `json:"status_code,omitempty"`
	LastError   string          `json:"last_error,omitempty"`
	AuthError   bool            `json:"auth_error,omitempty"`
}
type persistedSub struct {
	UUID        string    `json:"uuid,omitempty"`
	Version     int64     `json:"version"`
	ContentHash string    `json:"content_hash,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
	Available   bool      `json:"available"`
	Port        int       `json:"port,omitempty"`
	IP          string    `json:"ip,omitempty"`
	Key         string    `json:"key,omitempty"`
}
type persistedApply struct {
	AppliedAt *time.Time `json:"applied_at,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Files     []string   `json:"files,omitempty"`
}
type persisted struct {
	Provider      *persistedProvider      `json:"provider,omitempty"`
	Subscriptions map[string]persistedSub `json:"subscriptions"`
	LastOutput    string                  `json:"last_output_hash,omitempty"`
	AllUUID       string                  `json:"all_uuid,omitempty"`
	AutoPairs     *automatch.PairSet      `json:"auto_pairs,omitempty"`
	Apply         *persistedApply         `json:"apply,omitempty"`
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// New builds the service, loads state, performs an initial refresh.
func New(cfg *config.Config, log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.Default()
	}
	tmpl, err := v2ray.LoadTemplate(cfg.V2Ray.TemplateFile)
	if err != nil {
		return nil, err
	}
	writer, err := v2ray.NewWriter(v2ray.WriteOptions{OutputDir: cfg.OutputDir})
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg: cfg, log: log,
		provider: provider.New(cfg.Provider),
		tmpl:     tmpl, writer: writer,
		subs: map[string]*SubState{}, pairs: automatch.NewPairSet(),
		allUUID: "", now: time.Now,
		apply: ApplyStatus{Mode: "combined", OutputDir: cfg.OutputDir, UpToDate: true},
	}
	s.discovered = discover.Scan(s.discoverOptions())
	log.Info("发现代理配置", "files", s.discovered.Files, "inbounds", len(s.discovered.Inbounds))
	if fp, err := discover.Fingerprint(s.discoverOptions()); err != nil {
		log.Warn("计算代理配置指纹失败，热重载将不可用", "error", err)
		s.configReloadErr = err.Error()
	} else {
		s.configFP = fp
	}
	if cfg.DataDir != "" {
		s.statePath = filepath.Join(cfg.DataDir, "state.json")
		s.loadState()
	}
	if !uuidPattern.MatchString(s.allUUID) {
		u, err := newUUID()
		if err != nil {
			return nil, fmt.Errorf("生成 all UUID 失败: %w", err)
		}
		s.allUUID = u
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s.Refresh(ctx, true)
	return s, nil
}

func (s *Service) Config() *config.Config { return s.cfg }

// discoverOptions is the single source of truth for both scanning and
// fingerprinting proxy config sources.
func (s *Service) discoverOptions() discover.Options {
	return discover.Options{
		Files: s.cfg.ConfigFiles, Dirs: s.cfg.ConfigDirs, Processes: s.cfg.DiscoverProcesses,
	}
}

// ConfigReloaded reports when the proxy config was last reloaded at runtime.
func (s *Service) ConfigReloaded() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configReloadedAt
}

// ConfigReloadError reports the last proxy config fingerprint/reload error.
func (s *Service) ConfigReloadError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configReloadErr
}

func (s *Service) SubUUID(name string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if st, ok := s.subs[name]; ok {
		return st.UUID
	}
	return ""
}
func (s *Service) AllUUID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.allUUID
}

func (s *Service) RotateSubUUID(name string) (string, error) {
	u, err := newUUID()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.subs[name]
	if !ok {
		return "", fmt.Errorf("未知的订阅: %s", name)
	}
	st.UUID = u
	if p := s.pairs.Pairs[name]; p != nil {
		p.UUID = u
	}
	s.saveStateLocked()
	return u, nil
}
func (s *Service) RotateAllUUID() (string, error) {
	u, err := newUUID()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allUUID = u
	s.saveStateLocked()
	return u, nil
}
func (s *Service) RotateAllUUIDs() (string, error) {
	u, err := s.RotateAllUUID()
	if err != nil {
		return "", err
	}
	for name := range s.pairs.Pairs {
		if _, err := s.RotateSubUUID(name); err != nil {
			return "", err
		}
	}
	return u, nil
}

func (s *Service) AutoPairs() []AutoPairInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []AutoPairInfo
	for _, p := range s.pairs.Pairs {
		out = append(out, AutoPairInfo{
			RuleName: p.RuleName, InboundTag: p.InboundTag, TargetPort: p.TargetPort,
			PublicAddr: p.PublicAddr, UUID: p.UUID, Matched: p.Matched,
			Removed: p.Removed, Reason: p.Reason,
		})
	}
	return out
}

func (s *Service) RemoveAutoPair(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pairs.Remove(name) {
		return false
	}
	if st, ok := s.subs[name]; ok {
		st.Available = false
		st.Error = "已从列表移除"
		st.ErrorKind = ErrKindUnavailable
		st.Link = ""
		st.Node = nil
	}
	s.saveStateLocked()
	return true
}

func (s *Service) loadState() {
	b, err := os.ReadFile(s.statePath)
	if err != nil {
		return
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil {
		s.log.Warn("忽略损坏的状态文件", "error", err)
		return
	}
	if p.Provider != nil && len(p.Provider.Data) > 0 {
		var data any
		err := json.Unmarshal(p.Provider.Data, &data)
		if err == nil {
			var lastErr error
			if p.Provider.LastError != "" {
				lastErr = errors.New(p.Provider.LastError)
			}
			s.provider.Restore(data, p.Provider.FetchedAt, p.Provider.LastAttempt, p.Provider.StatusCode, lastErr, p.Provider.AuthError)
		}
	}
	for name, ps := range p.Subscriptions {
		st := &SubState{Name: name, UUID: ps.UUID, Version: ps.Version, ContentHash: ps.ContentHash,
			UpdatedAt: ps.UpdatedAt, Available: ps.Available, Port: ps.Port, IP: ps.IP, Key: ps.Key}
		s.subs[name] = st
		s.subOrder = append(s.subOrder, name)
	}
	s.lastOutputHash = p.LastOutput
	if uuidPattern.MatchString(p.AllUUID) {
		s.allUUID = p.AllUUID
	}
	if p.AutoPairs != nil {
		s.pairs = p.AutoPairs
	}
	if p.Apply != nil {
		s.apply.AppliedAt = p.Apply.AppliedAt
		s.apply.LastError = p.Apply.LastError
		s.apply.Files = p.Apply.Files
		s.apply.UpToDate = p.Apply.LastError == ""
	}
}

func (s *Service) saveStateLocked() {
	if s.statePath == "" {
		return
	}
	snap := s.provider.Snapshot()
	p := persisted{Subscriptions: map[string]persistedSub{}, LastOutput: s.lastOutputHash, AllUUID: s.allUUID, AutoPairs: s.pairs}
	pp := &persistedProvider{FetchedAt: snap.FetchedAt, LastAttempt: snap.LastAttempt,
		StatusCode: snap.StatusCode, AuthError: snap.AuthError}
	if snap.LastError != nil {
		pp.LastError = snap.LastError.Error()
	}
	if snap.HasData {
		if raw, err := json.Marshal(snap.Data); err == nil {
			pp.Data = raw
		}
	}
	p.Provider = pp
	for name, st := range s.subs {
		p.Subscriptions[name] = persistedSub{UUID: st.UUID, Version: st.Version, ContentHash: st.ContentHash,
			UpdatedAt: st.UpdatedAt, Available: st.Available, Port: st.Port, IP: st.IP, Key: st.Key}
	}
	p.Apply = &persistedApply{AppliedAt: s.apply.AppliedAt, LastError: s.apply.LastError, Files: s.apply.Files}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.statePath), 0o700); err != nil {
		return
	}
	tmp := s.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, s.statePath); err != nil {
		_ = os.Remove(tmp)
	}
}

func (s *Service) reconcile() {
	snap := s.provider.Snapshot()
	if !snap.HasData {
		return
	}
	raw, err := json.Marshal(snap.Data)
	if err != nil {
		return
	}
	rules, err := automatch.ParseGatelyRules(raw)
	if err != nil {
		s.log.Warn("解析 Gately 规则失败", "error", err)
		return
	}
	byPort := automatch.ByPort{}
	for _, in := range s.discovered.Inbounds {
		if in.Tag == "" {
			continue
		}
		if _, ok := byPort[in.Port]; !ok {
			byPort[in.Port] = in.Tag
		}
	}
	s.pairs.Reconcile(rules, byPort)
	for _, p := range s.pairs.Pairs {
		if !uuidPattern.MatchString(p.UUID) {
			if u, err := newUUID(); err == nil {
				p.UUID = u
			}
		}
	}
}

// reloadConfigIfChanged re-reads proxy config sources when their content
// fingerprint changes. Called at the start of every refresh, so both the
// periodic goroutine and POST /v1/refresh pick up config edits. The actual
// re-rendering happens in the normal reconcile/evaluate/applyOutput flow that
// follows in Refresh; this only refreshes s.discovered and records status.
func (s *Service) reloadConfigIfChanged() {
	fp, err := discover.Fingerprint(s.discoverOptions())
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if s.configReloadErr != err.Error() {
			s.log.Warn("计算代理配置指纹失败，跳过热重载", "error", err)
			s.configReloadErr = err.Error()
		}
		return
	}
	if s.configReloadErr != "" {
		s.log.Info("代理配置指纹恢复可用")
		s.configReloadErr = ""
	}
	if fp == s.configFP {
		return
	}
	first := s.configFP == ""
	s.configFP = fp
	before := s.discovered.Files
	s.discovered = discover.Scan(s.discoverOptions())
	s.configReloadedAt = s.now().UTC()
	if first {
		// First successful fingerprint: initial Scan in New already used it.
		return
	}
	s.log.Info("发现代理配置变化，已重新加载",
		"old_files", before, "files", s.discovered.Files, "inbounds", len(s.discovered.Inbounds))
}

// Refresh fetches upstream, reconciles matches, publishes and writes config.
func (s *Service) Refresh(ctx context.Context, force bool) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	s.reloadConfigIfChanged()

	snap, fetched, err := s.provider.Fetch(ctx, force)
	if err != nil {
		s.log.Warn("上游拉取失败", "error", err, "has_old_data", snap.HasData)
	} else if fetched {
		s.log.Info("上游拉取成功", "fetched_at", snap.FetchedAt)
	}

	s.mu.Lock()
	now := s.now().UTC()
	s.lastRefresh = now
	if err != nil {
		s.lastRefreshErr = err.Error()
	} else {
		s.lastRefreshErr = ""
	}
	s.reconcile()
	s.evaluateLocked(now)
	s.saveStateLocked()
	s.mu.Unlock()
	s.applyOutput()
}

func (s *Service) evaluateLocked(now time.Time) {
	// Rules by name for public addresses.
	ruleBy := map[string]automatch.Rule{}
	if snap := s.provider.Snapshot(); snap.HasData {
		if raw, err := json.Marshal(snap.Data); err == nil {
			if rules, err := automatch.ParseGatelyRules(raw); err == nil {
				for _, r := range rules {
					ruleBy[r.Name] = r
				}
			}
		}
	}
	var mappings []v2ray.Mapping
	names := map[string]bool{}
	for name, p := range s.pairs.Pairs {
		names[name] = true
		st, ok := s.subs[name]
		if !ok {
			st = &SubState{Name: name, Provider: "auto"}
			s.subs[name] = st
			s.subOrder = append(s.subOrder, name)
		}
		st.Provider = "auto"
		st.Format = "base64"
		st.Stale = false
		st.UUID = p.UUID
		st.Available, st.Link, st.Node, st.Port, st.IP, st.Key, st.Error, st.ErrorKind = false, "", nil, 0, "", "", "", ""
		if !p.Matched {
			st.Error = p.Reason
			if st.Error == "" {
				st.Error = "targetPort 无匹配"
			}
			st.ErrorKind = ErrKindUnavailable
		} else if in, ok := s.discovered.ByPort[p.TargetPort]; !ok {
			st.Error = "未找到对应的 v2ray/xray inbound"
			st.ErrorKind = ErrKindUnavailable
		} else {
			r := ruleBy[name]
			host := r.PublicIP
			if host == "" {
				host = "127.0.0.1"
			}
			node, nerr := sharelink.FromInbound(name, host, r.PublicPort, in.Protocol, in.UUID,
				in.Password, in.Method, in.Network, in.TLS, in.SNI, in.PublicKey, in.ShortID, in.Flow, in.Path)
			if nerr != nil {
				st.Error = nerr.Error()
				st.ErrorKind = ErrKindUnavailable
			} else {
				st.Available = true
				st.Port = r.PublicPort
				st.IP = host
				st.Node = &node
				st.Link = node.URI
				st.Key = p.RuleKey
				mappings = append(mappings, v2ray.Mapping{Name: name, Port: in.Port, IP: host, Key: p.RuleKey})
			}
		}
		content := "unavailable"
		if st.Available {
			content = st.Link
		}
		sum := sha256.Sum256([]byte(content))
		hash := hex.EncodeToString(sum[:])
		if hash != st.ContentHash {
			st.Version++
			st.ContentHash = hash
			st.UpdatedAt = now
		}
	}
	for name := range s.subs {
		if !names[name] {
			delete(s.subs, name)
		}
	}
	var order []string
	for _, n := range s.subOrder {
		if names[n] {
			order = append(order, n)
		}
	}
	s.subOrder = order
	s.pending = mappings
}

func (s *Service) applyOutput() {
	s.mu.RLock()
	mappings := append([]v2ray.Mapping(nil), s.pending...)
	available := 0
	for _, st := range s.subs {
		if st.Available {
			available++
		}
	}
	s.mu.RUnlock()

	s.mu.Lock()
	now := s.now().UTC()
	s.apply.LastAttempt = &now
	s.mu.Unlock()

	var files []v2ray.NamedFile
	var renderErr error
	if available == 0 {
		renderErr = fmt.Errorf("当前没有可用的映射，保留上一份 v2ray 输出不变")
	} else {
		data, err := s.tmpl.BuildCombined(mappings)
		if err != nil {
			renderErr = err
		} else {
			files = []v2ray.NamedFile{{Name: v2ray.CombinedFileName, Data: data}}
		}
	}
	if renderErr != nil {
		s.log.Warn("生成 v2ray 配置失败，保留上一份输出", "error", renderErr)
		s.mu.Lock()
		s.apply.LastError = renderErr.Error()
		s.apply.UpToDate = false
		s.saveStateLocked()
		s.mu.Unlock()
		return
	}
	h := sha256.New()
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		h.Write([]byte(f.Name))
		h.Write([]byte{0})
		h.Write(f.Data)
		h.Write([]byte{0})
	}
	outHash := hex.EncodeToString(h.Sum(nil))
	s.mu.RLock()
	same := outHash == s.lastOutputHash && s.apply.LastError == ""
	s.mu.RUnlock()
	if same {
		s.mu.Lock()
		s.apply.UpToDate = true
		s.mu.Unlock()
		return
	}
	err := s.writer.Apply(files)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	s.mu.Lock()
	now2 := s.now().UTC()
	s.apply.AppliedAt = &now2
	if err != nil {
		s.apply.LastError = err.Error()
		s.apply.UpToDate = false
		s.log.Warn("应用 v2ray 配置失败", "error", err)
	} else {
		s.lastOutputHash = outHash
		s.apply.LastError = ""
		s.apply.UpToDate = true
		s.apply.Files = names
		s.log.Info("v2ray 配置已更新", "files", names)
	}
	s.saveStateLocked()
	s.mu.Unlock()
}

func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.RefreshInterval.Duration)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Refresh(ctx, false)
		}
	}
}

func (s *Service) Subscription(name string) (SubState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.subs[name]
	if !ok {
		return SubState{}, false
	}
	return *st, true
}
func (s *Service) Subscriptions() []SubState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SubState, 0, len(s.subs))
	for _, n := range s.subOrder {
		if st, ok := s.subs[n]; ok {
			out = append(out, *st)
		}
	}
	return out
}
func (s *Service) Providers() []ProviderStatus {
	snap := s.provider.Snapshot()
	next := snap.LastAttempt.Add(s.cfg.RefreshInterval.Duration)
	st := ProviderStatus{Name: s.cfg.Provider.Name, URL: redactURL(s.cfg.Provider.URL),
		HasData: snap.HasData, FetchedAt: ptr(snap.FetchedAt), LastAttemptAt: ptr(snap.LastAttempt),
		StatusCode: snap.StatusCode, AuthError: snap.AuthError, Stale: snap.LastError != nil, NextRefreshAt: next}
	if snap.LastError != nil {
		st.LastError = snap.LastError.Error()
	}
	return []ProviderStatus{st}
}
func (s *Service) ApplyStatus() ApplyStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.apply
}
func (s *Service) Health() Health {
	provs := s.Providers()
	stale := 0
	for _, p := range provs {
		if p.Stale {
			stale++
		}
	}
	s.mu.RLock()
	h := Health{LastRefreshAt: s.lastRefresh, LastError: s.lastRefreshErr, StaleCount: stale,
		TotalSubs: len(s.subs), ConfigReloadedAt: s.configReloadedAt, ConfigReloadErr: s.configReloadErr}
	for _, st := range s.subs {
		if st.Available {
			h.AvailableSubs++
		}
	}
	s.mu.RUnlock()
	h.V2Ray = s.ApplyStatus()
	h.Status = "ok"
	if stale > 0 || h.LastError != "" {
		h.Status = "degraded"
	}
	return h
}

func redactURL(u string) string {
	if i := strings.Index(u, "?"); i >= 0 {
		u = u[:i]
	}
	return u
}
func ptr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	x := t
	return &x
}
