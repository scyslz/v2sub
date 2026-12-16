package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"v2sub/internal/config"
)

func testProvider(url string, retries int, minInterval, cacheTTL time.Duration) *Provider {
	return New(config.Provider{
		Name:        "gately",
		URL:         url,
		Headers:     map[string]string{"Authorization": "Bearer gtl_test"},
		Timeout:     config.Duration{Duration: 2 * time.Second},
		Retries:     retries,
		MinInterval: config.Duration{Duration: minInterval},
		CacheTTL:    config.Duration{Duration: cacheTTL},
	})
}

func TestFetchSuccessAndHeaders(t *testing.T) {
	var gotAuth, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		_, _ = w.Write([]byte(`[{"name":"nas","port":45678}]`))
	}))
	defer srv.Close()

	p := testProvider(srv.URL, 0, 0, 0)
	snap, fetched, err := p.Fetch(context.Background(), false)
	if err != nil || !fetched || !snap.HasData {
		t.Fatalf("fetch: snap=%+v fetched=%v err=%v", snap, fetched, err)
	}
	if gotAuth != "Bearer gtl_test" || gotAccept != "application/json" {
		t.Errorf("headers: auth=%q accept=%q", gotAuth, gotAccept)
	}
	if snap.StatusCode != 200 || snap.LastError != nil {
		t.Errorf("snapshot: %+v", snap)
	}
}

func TestFetchAuthErrors(t *testing.T) {
	for _, status := range []int{401, 403} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"令牌无效"}`))
		}))
		p := testProvider(srv.URL, 2, 0, 0)
		snap, fetched, err := p.Fetch(context.Background(), true)
		srv.Close()
		if err == nil || fetched || !errors.Is(err, ErrAuth) {
			t.Errorf("status %d: err=%v fetched=%v", status, err, fetched)
			continue
		}
		if !snap.AuthError || snap.HasData {
			t.Errorf("status %d: snap=%+v", status, snap)
		}
		if snap.StatusCode != status {
			t.Errorf("status %d: got %d", status, snap.StatusCode)
		}
	}
}

func TestFetchRetainsOldDataOnFailure(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`[{"name":"nas","state":{"publicAddr":"203.0.113.10:45678"}}]`))
	}))
	defer srv.Close()

	p := testProvider(srv.URL, 0, 0, 0)
	snap, fetched, err := p.Fetch(context.Background(), true)
	if err != nil || !fetched || !snap.HasData {
		t.Fatalf("first fetch: %v %v", err, fetched)
	}
	oldData, oldAt := snap.Data, snap.FetchedAt

	// 5xx failure keeps old data and marks error.
	fail.Store(true)
	snap, fetched, err = p.Fetch(context.Background(), true)
	if err == nil || fetched {
		t.Fatalf("expected failure, got fetched=%v err=%v", fetched, err)
	}
	if !snap.HasData || !reflect.DeepEqual(snap.Data, oldData) || !snap.FetchedAt.Equal(oldAt) {
		t.Errorf("old data not preserved: %+v", snap)
	}
	if snap.LastError == nil || snap.StatusCode != 500 {
		t.Errorf("error not recorded: %+v", snap)
	}

	// Malformed JSON likewise.
	fail.Store(false)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"name":`))
	})
	if _, fetched, err := p.Fetch(context.Background(), true); err == nil || fetched {
		t.Errorf("bad JSON should fail, got fetched=%v err=%v", fetched, err)
	}
	if !reflect.DeepEqual(p.Snapshot().Data, oldData) {
		t.Error("old data lost after bad JSON")
	}
}

func TestFetchDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect target must not be contacted")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()

	p := testProvider(srv.URL, 0, 0, 0)
	if _, _, err := p.Fetch(context.Background(), true); err == nil {
		t.Error("redirect should be an error")
	}
}

func TestFetchRetriesAndMinIntervalCache(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	p := testProvider(srv.URL, 2, time.Hour, time.Hour)
	_, fetched, err := p.Fetch(context.Background(), false)
	if err != nil || !fetched {
		t.Fatalf("retry fetch: fetched=%v err=%v", fetched, err)
	}
	if calls.Load() != 2 {
		t.Errorf("calls=%d want 2", calls.Load())
	}
	// Within min_interval / cache_ttl a non-forced fetch uses the cache.
	_, fetched, err = p.Fetch(context.Background(), false)
	if err != nil || fetched || calls.Load() != 2 {
		t.Errorf("cache not used: fetched=%v err=%v calls=%d", fetched, err, calls.Load())
	}
	// Forced fetch hits upstream again.
	_, fetched, err = p.Fetch(context.Background(), true)
	if err != nil || !fetched || calls.Load() != 3 {
		t.Errorf("forced fetch: fetched=%v err=%v calls=%d", fetched, err, calls.Load())
	}
}

func TestFetchTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	p := New(config.Provider{
		Name: "slow", URL: srv.URL, Timeout: config.Duration{Duration: 50 * time.Millisecond}, Retries: 0,
	})
	if _, fetched, err := p.Fetch(context.Background(), true); err == nil || fetched {
		t.Errorf("timeout should fail: fetched=%v err=%v", fetched, err)
	}
}

func TestRestoreAndNextRefresh(t *testing.T) {
	p := testProvider("http://127.0.0.1:1/x", 0, time.Minute, time.Minute)
	now := time.Now().UTC()
	p.Restore(map[string]any{"a": 1}, now.Add(-30*time.Second), now, 200, nil, false)
	snap := p.Snapshot()
	if !snap.HasData {
		t.Fatal("restore did not seed data")
	}
	// Seed does not overwrite existing data.
	p.Restore(map[string]any{"a": 2}, now, now, 200, nil, false)
	if p.Snapshot().Data.(map[string]any)["a"] != 1 {
		t.Error("restore overwrote existing data")
	}
	// A provider with restored data and no fetch attempt yet may refresh now.
	if nr := p.NextRefresh(now); nr.After(now) {
		t.Errorf("next refresh before any attempt should be now, got %v", nr)
	}
	// After a failed attempt, lastCall is recorded and NextRefresh waits min_interval.
	_, _, _ = p.Fetch(context.Background(), true)
	if nr := p.NextRefresh(time.Now().UTC()); nr.Before(time.Now().UTC().Add(50 * time.Second)) {
		t.Errorf("next refresh should respect min_interval, got %v", nr)
	}
	// Restored data is still served after the failed attempt.
	if !p.Snapshot().HasData || p.Snapshot().Data.(map[string]any)["a"] != 1 {
		t.Error("restored data lost after failed fetch")
	}
}
