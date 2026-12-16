// Package provider fetches and caches upstream JSON documents.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"v2sub/internal/config"
)

// ErrAuth marks upstream 401/403 responses.
var ErrAuth = errors.New("上游鉴权失败")

// Snapshot is the outcome of the last fetch attempt for a provider.
type Snapshot struct {
	// Data is the last successfully fetched and decoded document.
	Data any
	// FetchedAt is when Data was last successfully fetched.
	FetchedAt time.Time
	// LastAttempt is the time of the last fetch attempt.
	LastAttempt time.Time
	// StatusCode is the HTTP status of the last attempt (0 if no response).
	StatusCode int
	// LastError is the error of the last attempt.
	LastError error
	// AuthError is true when the last attempt failed with 401/403.
	AuthError bool
	// HasData is true once a successful fetch has happened.
	HasData bool
}

// Provider wraps one configured upstream with caching, min interval and retry.
type Provider struct {
	cfg    config.Provider
	client *http.Client

	mu       sync.Mutex
	snap     Snapshot
	lastCall time.Time
}

// New creates a provider from config.
func New(cfg config.Provider) *Provider {
	timeout := cfg.Timeout.Duration
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Provider{
		cfg: cfg,
		client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Never follow redirects: this avoids leaking the Authorization
				// header to another host.
				return http.ErrUseLastResponse
			},
		},
	}
}

// Name returns the provider name.
func (p *Provider) Name() string { return p.cfg.Name }

// Config returns a copy of the provider config.
func (p *Provider) Config() config.Provider {
	c := p.cfg
	c.Headers = make(map[string]string, len(p.cfg.Headers))
	for k, v := range p.cfg.Headers {
		c.Headers[k] = v
	}
	return c
}

// Snapshot returns a copy of the current snapshot.
func (p *Provider) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap
}

// NextRefresh reports when the provider may next be fetched from upstream.
func (p *Provider) NextRefresh(now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastCall.IsZero() {
		return now
	}
	t := p.lastCall
	if p.cfg.MinInterval.Duration > 0 {
		t = t.Add(p.cfg.MinInterval.Duration)
	}
	if p.cfg.CacheTTL.Duration > 0 && !p.snap.FetchedAt.IsZero() {
		if ct := p.snap.FetchedAt.Add(p.cfg.CacheTTL.Duration); ct.After(t) {
			t = ct
		}
	}
	if t.Before(now) {
		return now
	}
	return t
}

// Restore loads a persisted snapshot (used at startup so the last successful
// data keeps being served before the first fetch completes).
func (p *Provider) Restore(data any, fetchedAt, lastAttempt time.Time, status int, lastErr error, authErr bool) {
	if data == nil || fetchedAt.IsZero() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snap.HasData {
		return
	}
	p.snap.Data = data
	p.snap.FetchedAt = fetchedAt.UTC()
	p.snap.LastAttempt = lastAttempt.UTC()
	p.snap.StatusCode = status
	p.snap.LastError = lastErr
	p.snap.AuthError = authErr
	p.snap.HasData = true
}

// Fetch retrieves the upstream document. On failure the previous Data is kept
// and the error is recorded. fetched reports whether new data was obtained
// (false when the cache was used or the fetch failed).
//
// A non-forced call uses the cached document while cache_ttl has not expired
// and skips the network within min_interval. A forced call (manual refresh)
// bypasses both but still updates lastCall so the interval is respected by
// background refreshes afterwards.
func (p *Provider) Fetch(ctx context.Context, force bool) (snap Snapshot, fetched bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now().UTC()
	if !force {
		if p.snap.HasData && p.cfg.CacheTTL.Duration > 0 && now.Sub(p.snap.FetchedAt) < p.cfg.CacheTTL.Duration {
			return p.snap, false, nil
		}
		if !p.lastCall.IsZero() && p.cfg.MinInterval.Duration > 0 && now.Sub(p.lastCall) < p.cfg.MinInterval.Duration {
			return p.snap, false, nil
		}
	}
	p.lastCall = now
	p.snap.LastAttempt = now

	var lastErr error
	attempts := 1 + p.cfg.Retries
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				lastErr = ctx.Err()
				goto done
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			}
		}
		data, status, retryable, err := p.doFetch(ctx)
		p.snap.StatusCode = status
		if err == nil {
			p.snap.Data = data
			p.snap.FetchedAt = time.Now().UTC()
			p.snap.HasData = true
			p.snap.LastError = nil
			p.snap.AuthError = false
			return p.snap, true, nil
		}
		lastErr = err
		if !retryable {
			break
		}
	}
done:
	p.snap.LastError = lastErr
	var ae *authError
	p.snap.AuthError = errors.As(lastErr, &ae)
	return p.snap, false, lastErr
}

type authError struct {
	status int
	msg    string
}

func (e *authError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", ErrAuth.Error(), e.status, e.msg)
}

// Unwrap lets errors.Is(err, ErrAuth) succeed.
func (e *authError) Unwrap() error { return ErrAuth }

func (p *Provider) doFetch(ctx context.Context) (data any, status int, retryable bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.URL, nil)
	if err != nil {
		return nil, 0, false, fmt.Errorf("provider %q: 构造请求失败: %w", p.cfg.Name, err)
	}
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, 0, true, fmt.Errorf("provider %q: 请求上游失败: %w", p.cfg.Name, err)
	}
	defer resp.Body.Close()
	status = resp.StatusCode

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(body))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		// Do not echo arbitrary HTML bodies.
		if msg == "" || len(msg) > 200 {
			msg = http.StatusText(status)
		}
		hint := "令牌缺失或无效"
		if status == http.StatusForbidden {
			hint = "权限不足（需要 stun:read 且 STUN 模块已启用）"
		}
		return nil, status, false, &authError{status: status, msg: fmt.Sprintf("%s（%s）", msg, hint)}
	case status >= 300 && status < 400:
		return nil, status, false, fmt.Errorf("provider %q: 上游返回重定向 HTTP %d（不跟随重定向）", p.cfg.Name, status)
	case status < 200 || status >= 300:
		retryable = status >= 500 || status == http.StatusTooManyRequests
		return nil, status, retryable, fmt.Errorf("provider %q: 上游返回 HTTP %d", p.cfg.Name, status)
	}

	const maxBody = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, status, true, fmt.Errorf("provider %q: 读取响应失败: %w", p.cfg.Name, err)
	}
	if len(body) > maxBody {
		return nil, status, false, fmt.Errorf("provider %q: 响应超过 %d 字节上限", p.cfg.Name, maxBody)
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, status, false, fmt.Errorf("provider %q: 响应不是合法 JSON: %w", p.cfg.Name, err)
	}
	// Reject trailing garbage after the first JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, status, false, fmt.Errorf("provider %q: 响应 JSON 后存在多余内容", p.cfg.Name)
	}
	return v, status, false, nil
}
