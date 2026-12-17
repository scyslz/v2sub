package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"v2sub/internal/config"
)

func TestFetchAndKeepSnapshot(t *testing.T) {
	status := 200
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gtl_test" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`[{"name":"x"}]`))
	}))
	defer up.Close()
	p := New(config.Provider{Name: "gately", URL: up.URL, Headers: map[string]string{"Authorization": "Bearer gtl_test"}})
	snap, fetched, err := p.Fetch(context.Background(), true)
	if err != nil || !fetched || !snap.HasData {
		t.Fatalf("first fetch: %v %v %+v", err, fetched, snap)
	}
	status = 500
	_, fetched, err = p.Fetch(context.Background(), true)
	if err == nil || fetched {
		t.Errorf("failed fetch should keep snapshot: %v %v", err, fetched)
	}
	if !p.Snapshot().HasData || p.Snapshot().StatusCode != 500 {
		t.Errorf("snapshot after failure: %+v", p.Snapshot())
	}
}
