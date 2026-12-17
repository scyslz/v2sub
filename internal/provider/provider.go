// Package provider fetches the Gately STUN rules JSON. On failure it keeps
// the last successful snapshot.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"v2sub/internal/config"
)

// ErrAuth marks upstream 401/403 responses.
var ErrAuth = errors.New("上游鉴权失败")

type Snapshot struct {
	Data        any
	FetchedAt   time.Time
	LastAttempt time.Time
	StatusCode  int
	LastError   error
	AuthError   bool
	HasData     bool
}

type Provider struct {
	cfg    config.Provider
	client *http.Client

	mu   sync.Mutex
	snap Snapshot
}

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
				return http.ErrUseLastResponse
			},
		},
	}
}

func (p *Provider) Name() string { return p.cfg.Name }

func (p *Provider) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap
}

func (p *Provider) NextRefresh(now time.Time) time.Time { return now }

func (p *Provider) Restore(data any, fetchedAt, lastAttempt time.Time, status int, lastErr error, authErr bool) {
	if data == nil || fetchedAt.IsZero() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snap.HasData {
		return
	}
	p.snap = Snapshot{Data: data, FetchedAt: fetchedAt.UTC(), LastAttempt: lastAttempt.UTC(),
		StatusCode: status, LastError: lastErr, AuthError: authErr, HasData: true}
}

// Fetch retrieves the upstream document. On failure the previous data is kept.
func (p *Provider) Fetch(ctx context.Context, force bool) (Snapshot, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now().UTC()
	p.snap.LastAttempt = now
	data, status, err := p.doFetch(ctx)
	p.snap.StatusCode = status
	if err == nil {
		p.snap.Data = data
		p.snap.FetchedAt = now
		p.snap.HasData = true
		p.snap.LastError = nil
		p.snap.AuthError = false
		return p.snap, true, nil
	}
	p.snap.LastError = err
	var ae *authError
	p.snap.AuthError = errors.As(err, &ae)
	return p.snap, false, err
}

type authError struct{ status int }

func (e *authError) Error() string { return fmt.Sprintf("上游鉴权失败 (HTTP %d)", e.status) }

func (p *Provider) doFetch(ctx context.Context) (any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.URL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if res.StatusCode == 401 || res.StatusCode == 403 {
			return nil, res.StatusCode, &authError{status: res.StatusCode}
		}
		return nil, res.StatusCode, fmt.Errorf("上游 HTTP %d", res.StatusCode)
	}
	var data any
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, res.StatusCode, fmt.Errorf("上游 JSON 解析失败: %w", err)
	}
	return data, res.StatusCode, nil
}
