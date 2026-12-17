// Package service wires extraction, publishing and v2ray config generation
// into a refreshable state machine.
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
	"v2sub/internal/extract"
	"v2sub/internal/provider"
	"v2sub/internal/sharelink"
	"v2sub/internal/v2ray"
)

// Error kinds exposed in metadata.
const (
	ErrKindNotFound     = "not_found"        // rule missing in current snapshot
	ErrKindUnavailable  = "unavailable"      // rule exists but not usable (disabled / status / empty)
	ErrKindInvalid      = "invalid_value"    // matched value is not a valid port
	ErrKindProviderDown = "provider_no_data" // provider never had a successful fetch
	ErrKindRender       = "render_error"     // client link could not be rendered
)

// SubState is the published state of one subscription.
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
	Warning     string          `json:"warning,omitempty"`
	Format      string          `json:"format"`
	UUID        string          `json:"uuid,omitempty"`
	Node        *sharelink.Node `json:"-"`
	Link        string          `json:"-"`
}

// Clone returns a copy safe to hand out.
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

// ApplyStatus reports the last v2ray output application.
type ApplyStatus struct {
	Mode        string     `json:"mode"`
	OutputDir   string     `json:"output_dir"`
	Files       []string   `json:"files,omitempty"`
	Removed     []string   `json:"removed,omitempty"`
	CommandRan  string     `json:"command_ran,omitempty"`
	AppliedAt   *time.Time `json:"applied_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	UpToDate    bool       `json:"up_to_date"`
	LastAttempt *time.Time `json:"last_attempt_at,omitempty"`
}

// Service is the core application.
type Service struct {
	cfg       *config.Config
	log       *slog.Logger
	providers map[string]*provider.Provider
	provOrder []string
	tmpl      *v2ray.Template
	writer    *v2ray.Writer

	refreshMu sync.Mutex

	mu              sync.RWMutex
	subs            map[string]*SubState
	subOrder        []string
	lastRefresh     time.Time
	lastRefreshErr  string
	apply           ApplyStatus
	lastOutputHash  string
	allUUID         string
	legacySubUUID   string
	discoveredPorts map[string]int     // inbound tag -> port (legacy matching)
	discovered      discover.Result    // full discovery for auto-match
	autoPairs       *automatch.PairSet // targetPort-matched rule↔inbound pairs
	autoEnabled     bool               // auto-match mode enabled
	statePath       string
	now             func() time.Time
	refreshInterval time.Duration
	pendingMappings []v2ray.Mapping
}

// persisted is the on-disk state kept in data_dir between runs.
type persisted struct {
	Providers     map[string]persistedProvider `json:"providers"`
	Subscriptions map[string]persistedSub      `json:"subscriptions"`
	LastOutput    string                       `json:"last_output_hash,omitempty"`
	AllUUID       string                       `json:"all_uuid,omitempty"`
	SubUUID       string                       `json:"sub_uuid,omitempty"` // legacy global UUID, migrated to allUUID
	AutoPairs     *automatch.PairSet           `json:"auto_pairs,omitempty"`
	Apply         *persistedApply              `json:"apply,omitempty"`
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

// uuidPattern guards against a corrupted state file injecting path separators
// into the subscription URL prefix.
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// newUUID returns a random RFC 4122 version 4 UUID.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// New builds the service, loads persisted state and performs the initial
// refresh. Template/config errors are returned; upstream errors are not.
func New(cfg *config.Config, log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.Default()
	}
	tmpl, err := v2ray.LoadTemplate(cfg.V2Ray.TemplateFile)
	if err != nil {
		return nil, err
	}
	writer, err := v2ray.NewWriter(v2ray.WriteOptions{
		OutputDir: cfg.OutputDir,
		Apply:     "write_only",
	})
	if err != nil {
		return nil, err
	}

	s := &Service{
		cfg:             cfg,
		log:             log,
		providers:       map[string]*provider.Provider{},
		tmpl:            tmpl,
		writer:          writer,
		subs:            map[string]*SubState{},
		now:             time.Now,
		refreshInterval: cfg.RefreshInterval.Duration,
	}
	for _, pc := range cfg.Providers {
		s.providers[pc.Name] = provider.New(pc)
		s.provOrder = append(s.provOrder, pc.Name)
	}
	for _, sc := range cfg.Subscriptions {
		format := sc.Format
		if format == "" {
			format = cfg.Format
		}
		s.subs[sc.Name] = &SubState{
			Name:     sc.Name,
			Provider: sc.Provider,
			Format:   format,
		}
		s.subOrder = append(s.subOrder, sc.Name)
	}
	s.apply = ApplyStatus{Mode: cfg.V2Ray.Mode, OutputDir: cfg.OutputDir, UpToDate: true}
	s.autoEnabled = cfg.AutoMatch
	s.autoPairs = automatch.NewPairSet()

	if cfg.DiscoverServerPorts || cfg.AutoMatch {
		res := discover.Scan(discover.Options{
			Files:     cfg.ConfigFiles,
			Dirs:      cfg.ConfigDirs,
			Processes: cfg.DiscoverProcesses,
		})
		s.discovered = res
		s.discoveredPorts = map[string]int{}
		for _, in := range res.Inbounds {
			if in.Tag != "" {
				s.discoveredPorts[in.Tag] = in.Port
			}
		}
		if len(res.Files) > 0 {
			log.Info("发现代理配置", "files", res.Files, "inbounds", len(res.Inbounds))
		} else {
			log.Warn("已启用端口发现，但未发现可用的代理配置；将回退到配置/动态端口")
		}
	}

	if cfg.DataDir != "" {
		s.statePath = filepath.Join(cfg.DataDir, "state.json")
		s.loadState()
	}
	// Each subscription gets its own UUID so one link cannot reach another;
	// /sub/all gets a separate one. Persist them so URLs survive restarts.
	if !uuidPattern.MatchString(s.allUUID) {
		if uuidPattern.MatchString(s.legacySubUUID) {
			s.allUUID = s.legacySubUUID // migrate the old global UUID to the all-link
		} else {
			u, err := newUUID()
			if err != nil {
				return nil, fmt.Errorf("生成 all UUID 失败: %w", err)
			}
			s.allUUID = u
		}
	}
	for _, st := range s.subs {
		if !uuidPattern.MatchString(st.UUID) {
			u, err := newUUID()
			if err != nil {
				return nil, fmt.Errorf("生成订阅 %s 的 UUID 失败: %w", st.Name, err)
			}
			st.UUID = u
		}
	}
	s.saveStateLocked()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s.Refresh(ctx, true)
	return s, nil
}

// Config returns the service config.
func (s *Service) Config() *config.Config { return s.cfg }

// AutoPairInfo is the panel-facing view of a matched/mismatched pair.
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

// AutoPairs returns a snapshot of all remembered auto-match pairs.
func (s *Service) AutoPairs() []AutoPairInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []AutoPairInfo
	if s.autoPairs == nil {
		return out
	}
	for _, p := range s.autoPairs.Pairs {
		out = append(out, AutoPairInfo{
			RuleName: p.RuleName, InboundTag: p.InboundTag, TargetPort: p.TargetPort,
			PublicAddr: p.PublicAddr, UUID: p.UUID, Matched: p.Matched,
			Removed: p.Removed, Reason: p.Reason,
		})
	}
	return out
}

// RemoveAutoPair marks a pair as manually removed. It stays removed across
// refreshes and restarts; the operator can re-enable by clearing state if needed.
func (s *Service) RemoveAutoPair(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.autoPairs == nil || !s.autoPairs.Remove(name) {
		return false
	}
	if st, ok := s.subs[name]; ok {
		st.Available = false
		st.Error = "已手动移除自动匹配"
		st.ErrorKind = ErrKindUnavailable
		st.Link = ""
		st.Node = nil
	}
	s.saveStateLocked()
	return true
}

// serverPortFor resolves the port the v2ray server listens on for a
// subscription. Precedence: explicit server_port > discovered inbound port
// (matched by tag == subscription name) > dynamic public port.
func (s *Service) serverPortFor(sc config.Subscription, dynamic int) int {
	if sc.ServerPort > 0 {
		return sc.ServerPort
	}
	if s.discoveredPorts != nil {
		if p, ok := s.discoveredPorts[sc.Name]; ok {
			return p
		}
	}
	return dynamic
}

// SubUUID is the UUID of one subscription, used in /sub/<uuid>/<name>.
func (s *Service) SubUUID(name string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if st, ok := s.subs[name]; ok {
		return st.UUID
	}
	return ""
}

// AllUUID is the UUID for /sub/<uuid>, the combined subscription.
func (s *Service) AllUUID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.allUUID
}

// RotateSubUUID rotates one subscription's UUID. Other subscriptions keep
// theirs, so their published links stay valid.
func (s *Service) RotateSubUUID(name string) (string, error) {
	u, err := newUUID()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	st, ok := s.subs[name]
	if !ok {
		s.mu.Unlock()
		return "", fmt.Errorf("未知的订阅: %s", name)
	}
	st.UUID = u
	s.saveStateLocked()
	s.mu.Unlock()
	return u, nil
}

// RotateAllUUID rotates the UUID of the combined subscription.
func (s *Service) RotateAllUUID() (string, error) {
	u, err := newUUID()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.allUUID = u
	s.saveStateLocked()
	s.mu.Unlock()
	return u, nil
}

// RotateAllUUIDs rotates every subscription UUID and the all-link UUID.
func (s *Service) RotateAllUUIDs() (string, error) {
	u, err := s.RotateAllUUID()
	if err != nil {
		return "", err
	}
	for name := range s.subs {
		if _, err := s.RotateSubUUID(name); err != nil {
			return "", err
		}
	}
	return u, nil
}

func (s *Service) loadState() {
	b, err := os.ReadFile(s.statePath)
	if err != nil {
		return
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil {
		s.log.Warn("忽略损坏的状态文件", "path", s.statePath, "error", err)
		return
	}
	for name, pp := range p.Providers {
		prov, ok := s.providers[name]
		if !ok {
			continue
		}
		if len(pp.Data) > 0 && !pp.FetchedAt.IsZero() {
			data, err := extract.DecodeJSON(pp.Data)
			if err == nil {
				var lastErr error
				if pp.LastError != "" {
					lastErr = errors.New(pp.LastError)
				}
				prov.Restore(data, pp.FetchedAt, pp.LastAttempt, pp.StatusCode, lastErr, pp.AuthError)
			}
		}
	}
	for name, ps := range p.Subscriptions {
		st, ok := s.subs[name]
		if !ok {
			continue
		}
		st.Version = ps.Version
		st.ContentHash = ps.ContentHash
		st.UpdatedAt = ps.UpdatedAt
		st.Available = ps.Available
		st.Port = ps.Port
		st.IP = ps.IP
		st.Key = ps.Key
	}
	s.lastOutputHash = p.LastOutput
	if p.AutoPairs != nil {
		s.autoPairs = p.AutoPairs
		if s.autoPairs.Pairs == nil {
			s.autoPairs.Pairs = map[string]*automatch.Pair{}
		}
	}
	if uuidPattern.MatchString(p.AllUUID) {
		s.allUUID = p.AllUUID
	}
	if uuidPattern.MatchString(p.SubUUID) {
		s.legacySubUUID = p.SubUUID
	}
	for name, ps := range p.Subscriptions {
		if st, ok := s.subs[name]; ok && uuidPattern.MatchString(ps.UUID) {
			st.UUID = ps.UUID
		}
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
	p := persisted{
		Providers:     map[string]persistedProvider{},
		Subscriptions: map[string]persistedSub{},
		LastOutput:    s.lastOutputHash,
		AllUUID:       s.allUUID,
		AutoPairs:     s.autoPairs,
	}
	for name, prov := range s.providers {
		snap := prov.Snapshot()
		pp := persistedProvider{
			FetchedAt:   snap.FetchedAt,
			LastAttempt: snap.LastAttempt,
			StatusCode:  snap.StatusCode,
			AuthError:   snap.AuthError,
		}
		if snap.LastError != nil {
			pp.LastError = snap.LastError.Error()
		}
		if snap.HasData {
			if raw, err := json.Marshal(snap.Data); err == nil {
				pp.Data = raw
			}
		}
		p.Providers[name] = pp
	}
	for name, st := range s.subs {
		p.Subscriptions[name] = persistedSub{
			UUID: st.UUID, Version: st.Version, ContentHash: st.ContentHash, UpdatedAt: st.UpdatedAt,
			Available: st.Available, Port: st.Port, IP: st.IP, Key: st.Key,
		}
	}
	p.Apply = &persistedApply{AppliedAt: s.apply.AppliedAt, LastError: s.apply.LastError, Files: s.apply.Files}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		s.log.Warn("序列化状态失败", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.statePath), 0o700); err != nil {
		s.log.Warn("创建 data_dir 失败", "error", err)
		return
	}
	tmp := s.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		s.log.Warn("写入状态失败", "error", err)
		return
	}
	if err := os.Rename(tmp, s.statePath); err != nil {
		s.log.Warn("保存状态失败", "error", err)
		_ = os.Remove(tmp)
	}
}

// reconcileAutoMatches pairs fresh Gately rules with discovered inbounds and
// updates the persisted pair set. New matches are added; drifted ones are kept
// and marked; manually removed ones stay removed.
func (s *Service) reconcileAutoMatches() {
	if !s.autoEnabled || s.autoPairs == nil {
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
	for _, name := range s.provOrder {
		snap := s.providers[name].Snapshot()
		if !snap.HasData {
			continue
		}
		raw, err := json.Marshal(snap.Data)
		if err != nil {
			continue
		}
		rules, err := automatch.ParseGatelyRules(raw)
		if err != nil {
			s.log.Warn("解析 Gately 规则失败", "provider", name, "error", err)
			continue
		}
		s.autoPairs.Reconcile(rules, byPort)
	}
	// Assign a stable subscription UUID to every new pair.
	for _, p := range s.autoPairs.Pairs {
		if !uuidPattern.MatchString(p.UUID) {
			u, err := newUUID()
			if err == nil {
				p.UUID = u
			}
		}
	}
}

// Refresh fetches providers (honouring cache_ttl/min_interval unless force),
// re-evaluates all subscriptions, persists state and applies v2ray configs
// when the generated output changed.
func (s *Service) Refresh(ctx context.Context, force bool) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	now := s.now().UTC()
	// 1. Fetch providers (sequentially; independent providers could be
	// parallelised, but the count is small and retries already bound latency).
	type fetchResult struct {
		name    string
		fetched bool
		err     error
	}
	results := make([]fetchResult, 0, len(s.provOrder))
	for _, name := range s.provOrder {
		prov := s.providers[name]
		snap, fetched, err := prov.Fetch(ctx, force)
		results = append(results, fetchResult{name: name, fetched: fetched, err: err})
		if err != nil {
			s.log.Warn("上游拉取失败", "provider", name, "error", err, "has_old_data", snap.HasData)
		} else if fetched {
			s.log.Info("上游拉取成功", "provider", name, "fetched_at", snap.FetchedAt)
		}
	}

	s.mu.Lock()
	var refreshErrs []string
	for _, r := range results {
		if r.err != nil {
			refreshErrs = append(refreshErrs, fmt.Sprintf("%s: %v", r.name, r.err))
		}
	}
	if len(refreshErrs) > 0 {
		s.lastRefreshErr = strings.Join(refreshErrs, "; ")
	} else {
		s.lastRefreshErr = ""
	}
	s.lastRefresh = now
	s.reconcileAutoMatches()
	s.evaluateLocked(now)
	s.saveStateLocked()
	s.mu.Unlock()

	// 2. Apply v2ray config if the desired output changed.
	s.applyOutput(ctx)
}

// syncAutoSubscriptions materialises auto-matched pairs as subscriptions. The
// client link is rendered from the discovered server inbound (reality/ss aware)
// and the rule's public address; the server port is the discovered port.
func (s *Service) syncAutoSubscriptions(now time.Time) {
	if !s.autoEnabled || s.autoPairs == nil {
		return
	}
	// In auto-match mode the server config is built from matched inbounds.
	var autoMappings []v2ray.Mapping
	// Find a provider with Gately data for the rule snapshot.
	var rawRules json.RawMessage
	for _, name := range s.provOrder {
		snap := s.providers[name].Snapshot()
		if !snap.HasData {
			continue
		}
		if b, err := json.Marshal(snap.Data); err == nil {
			rawRules = b
			break
		}
	}
	if rawRules == nil {
		return
	}
	rules, err := automatch.ParseGatelyRules(rawRules)
	if err != nil {
		return
	}
	ruleBy := map[string]automatch.Rule{}
	for _, r := range rules {
		ruleBy[r.Name] = r
	}
	for name, p := range s.autoPairs.Pairs {
		st, exists := s.subs[name]
		if !exists {
			st = &SubState{Name: name, Format: s.cfg.Format, UUID: p.UUID}
			s.subs[name] = st
			s.subOrder = append(s.subOrder, name)
		}
		st.UUID = p.UUID
		st.Stale = false
		st.Warning = ""
		st.Node, st.Link, st.Available, st.Port, st.IP, st.Error, st.ErrorKind = nil, "", false, 0, "", "", ""
		r := ruleBy[name]
		if !p.Matched || p.Removed {
			st.Error = p.Reason
			if st.Error == "" {
				st.Error = "targetPort 与本地 v2ray/xray 监听端口不匹配"
			}
			st.ErrorKind = ErrKindUnavailable
			continue
		}
		in, ok := s.discovered.ByPort[p.TargetPort]
		if !ok {
			st.Error = "未找到对应的 v2ray/xray inbound 参数"
			st.ErrorKind = ErrKindUnavailable
			continue
		}
		host := r.PublicIP
		if host == "" {
			host = "127.0.0.1"
		}
		node, nerr := sharelink.FromInbound(name, host, r.PublicPort,
			in.Protocol, in.UUID, in.Password, in.Method,
			in.Network, in.TLS, in.SNI, in.PublicKey, in.ShortID, in.Flow, in.Path)
		if nerr != nil {
			st.Error = nerr.Error()
			st.ErrorKind = ErrKindRender
			continue
		}
		st.Available = true
		st.Port = r.PublicPort
		st.IP = host
		st.Node = &node
		st.Link = node.URI
		st.Provider = "auto"
		autoMappings = append(autoMappings, v2ray.Mapping{Name: name, Port: in.Port, IP: host, Key: p.RuleKey})
	}
	s.pendingMappings = autoMappings

	// Version/content hash for auto subscriptions.
	for name := range s.autoPairs.Pairs {
		st, ok := s.subs[name]
		if !ok {
			continue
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
}

func (s *Service) evaluateLocked(now time.Time) {
	s.syncAutoSubscriptions(now)
	subCfg := map[string]config.Subscription{}
	for _, sc := range s.cfg.Subscriptions {
		subCfg[sc.Name] = sc
	}
	var mappings []v2ray.Mapping
	// In auto-match mode only matched pairs are published; configured
	// subscriptions are ignored (they exist only to satisfy config validation).
	if s.autoEnabled {
		for name, st := range s.subs {
			if _, auto := s.autoPairs.Pairs[name]; !auto {
				st.Available = false
				st.Link = ""
				st.Node = nil
				st.Error = "auto_match 模式下忽略此手工订阅"
				st.ErrorKind = ErrKindUnavailable
			}
		}
		return // pendingMappings already set by syncAutoSubscriptions
	}
	for _, name := range s.subOrder {
		if s.autoPairs != nil {
			if _, auto := s.autoPairs.Pairs[name]; auto {
				continue // materialised by syncAutoSubscriptions
			}
		}
		st := s.subs[name]
		sc := subCfg[name]
		prov := s.providers[sc.Provider]
		snap := prov.Snapshot()
		st.Stale = !snap.HasData || snap.LastError != nil
		st.Warning = ""
		st.Node = nil
		st.Link = ""
		st.Available = false
		st.Port = 0
		st.IP = ""
		st.Key = ""

		switch {
		case !snap.HasData:
			st.ErrorKind = ErrKindProviderDown
			if snap.LastError != nil {
				st.Error = fmt.Sprintf("provider %q 尚未成功拉取: %v", sc.Provider, snap.LastError)
			} else {
				st.Error = fmt.Sprintf("provider %q 尚未成功拉取", sc.Provider)
			}
		default:
			spec := extract.Spec{
				Path: sc.Port.Path, Selector: sc.Port.Selector, NameField: sc.Port.NameField,
				ValueField: sc.Port.ValueField, StatusField: sc.Port.StatusField, StatusOK: sc.Port.StatusOK,
				EnabledField: sc.Port.EnabledField, IPField: sc.Port.IPField,
			}
			res, err := extract.Resolve(snap.Data, spec, name, sc.Provider)
			if err != nil {
				st.Error = err.Error()
				switch extract.KindOf(err) {
				case extract.KindNotFound:
					st.ErrorKind = ErrKindNotFound
				case extract.KindUnavailable:
					st.ErrorKind = ErrKindUnavailable
				default:
					st.ErrorKind = ErrKindInvalid
				}
				if snap.LastError != nil {
					st.Error += fmt.Sprintf("（上游当前不可达，使用上次成功快照: %v）", snap.LastError)
				}
			} else {
				st.Warning = res.Warning
				if res.Warning != "" {
					s.log.Warn("订阅取值警告", "name", name, "warning", res.Warning)
				}
				ip := res.IP
				node, rerr := sharelink.Render(sc.Client, name, res.Port, ip, res.Key)
				if rerr != nil {
					st.ErrorKind = ErrKindRender
					st.Error = rerr.Error()
				} else {
					st.Available = true
					st.Port = res.Port
					st.IP = ip
					st.Key = res.Key
					st.Node = &node
					st.Link = node.URI
					st.Error = ""
					st.ErrorKind = ""
					// The v2ray server listens on a fixed forward/local port;
					// the client subscription link uses the dynamic public port.
					serverPort := s.serverPortFor(sc, res.Port)
					mappings = append(mappings, v2ray.Mapping{Name: name, Port: serverPort, IP: ip, Key: res.Key})
				}
			}
		}

		// Version/content hash: change when the published content changes.
		// Auto-matched subscriptions are versioned in syncAutoSubscriptions.
		_, auto := false, false
		if s.autoPairs != nil {
			_, auto = s.autoPairs.Pairs[name]
		}
		if !auto {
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
		if st.UpdatedAt.IsZero() {
			st.UpdatedAt = now
		}
	}
	s.pendingMappings = mappings
}

// ApplyOutput builds and writes v2ray configs for the current usable mappings.
func (s *Service) applyOutput(ctx context.Context) {
	// Expose the mappings captured during evaluation.
	mappings := s.pendingMappings
	s.pendingMappings = nil

	s.mu.RLock()
	available := 0
	for _, st := range s.subs {
		if st.Available {
			available++
		}
	}
	s.mu.RUnlock()

	s.mu.Lock()
	now := s.now().UTC()
	attempt := now
	s.apply.LastAttempt = &attempt
	s.mu.Unlock()

	var files []v2ray.NamedFile
	var renderErr error
	if available == 0 {
		renderErr = fmt.Errorf("当前没有可用的映射，保留上一份 v2ray 输出不变")
	} else if s.cfg.V2Ray.Mode == "combined" {
		data, err := s.tmpl.BuildCombined(mappings)
		if err != nil {
			renderErr = err
		} else {
			files = []v2ray.NamedFile{{Name: v2ray.CombinedFileName, Data: data}}
		}
	} else {
		f, err := s.tmpl.BuildPerMapping(mappings)
		if err != nil {
			renderErr = err
		} else {
			files = f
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

	// Hash the desired output set; skip writing when unchanged.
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
	sameOutput := outHash == s.lastOutputHash && s.apply.LastError == ""
	s.mu.RUnlock()
	if sameOutput {
		s.mu.Lock()
		s.apply.UpToDate = true
		s.mu.Unlock()
		return
	}

	res, err := s.writer.Apply(ctx, files)
	s.mu.Lock()
	appliedAt := s.now().UTC()
	s.apply.AppliedAt = &appliedAt
	if err != nil {
		s.apply.LastError = err.Error()
		s.apply.UpToDate = false
		s.log.Warn("应用 v2ray 配置失败", "error", err)
	} else {
		s.lastOutputHash = outHash
		s.apply.LastError = ""
		s.apply.UpToDate = true
		s.apply.Files = res.Files
		s.apply.Removed = res.Removed
		s.apply.CommandRan = res.CommandRan
		s.log.Info("v2ray 配置已更新", "mode", s.cfg.V2Ray.Mode, "files", res.Files, "command", res.CommandRan)
	}
	s.saveStateLocked()
	s.mu.Unlock()
}

// Run starts the periodic refresh loop and blocks until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.refreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rctx, cancel := context.WithTimeout(ctx, s.refreshInterval+time.Minute)
			s.Refresh(rctx, false)
			cancel()
		}
	}
}

// --- Read APIs ---

// Subscription returns a copy of the named subscription state.
func (s *Service) Subscription(name string) (SubState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.subs[name]
	if !ok {
		return SubState{}, false
	}
	cp := *st
	if st.Node != nil {
		n := *st.Node
		cp.Node = &n
	}
	return cp, true
}

// Subscriptions returns copies of all subscription states in config order.
func (s *Service) Subscriptions() []SubState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SubState, 0, len(s.subOrder))
	for _, name := range s.subOrder {
		st := s.subs[name]
		cp := *st
		if st.Node != nil {
			n := *st.Node
			cp.Node = &n
		}
		out = append(out, cp)
	}
	return out
}

// Providers returns status for every provider in config order.
func (s *Service) Providers() []ProviderStatus {
	now := s.now().UTC()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ProviderStatus, 0, len(s.provOrder))
	for _, name := range s.provOrder {
		prov := s.providers[name]
		snap := prov.Snapshot()
		ps := ProviderStatus{
			Name:          name,
			URL:           sanitizeURL(prov.Config().URL),
			HasData:       snap.HasData,
			StatusCode:    snap.StatusCode,
			AuthError:     snap.AuthError,
			Stale:         !snap.HasData || snap.LastError != nil,
			NextRefreshAt: prov.NextRefresh(now),
		}
		if snap.LastError != nil {
			ps.LastError = snap.LastError.Error()
		}
		if snap.HasData && !snap.FetchedAt.IsZero() {
			t := snap.FetchedAt
			ps.FetchedAt = &t
		}
		if !snap.LastAttempt.IsZero() {
			t := snap.LastAttempt
			ps.LastAttemptAt = &t
		}
		out = append(out, ps)
	}
	return out
}

func sanitizeURL(raw string) string {
	// Strip userinfo, query and fragment to avoid leaking tokens.
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		if at := strings.LastIndex(rest, "@"); at >= 0 {
			raw = raw[:i+3] + rest[at+1:]
		}
	}
	return raw
}

// ApplyStatus returns the current v2ray apply status.
func (s *Service) ApplyStatus() ApplyStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.apply
	cp.Files = append([]string(nil), s.apply.Files...)
	cp.Removed = append([]string(nil), s.apply.Removed...)
	return cp
}

// Health is the /healthz payload plus refresh info.
type Health struct {
	Status        string      `json:"status"`
	LastRefreshAt time.Time   `json:"last_refresh_at"`
	LastError     string      `json:"last_refresh_error,omitempty"`
	StaleCount    int         `json:"stale_providers"`
	AvailableSubs int         `json:"available_subscriptions"`
	TotalSubs     int         `json:"total_subscriptions"`
	V2Ray         ApplyStatus `json:"v2ray"`
}

// Health returns the current health snapshot.
func (s *Service) Health() Health {
	provs := s.Providers()
	stale := 0
	for i := range provs {
		if provs[i].Stale {
			stale++
		}
	}
	s.mu.RLock()
	h := Health{
		LastRefreshAt: s.lastRefresh,
		LastError:     s.lastRefreshErr,
		StaleCount:    stale,
		TotalSubs:     len(s.subOrder),
	}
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
