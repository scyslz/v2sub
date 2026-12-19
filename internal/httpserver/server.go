// Package httpserver exposes subscription and status endpoints.
package httpserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"

	"v2sub/internal/service"
	"v2sub/internal/sharelink"
	"v2sub/internal/webui"
)

// Server is the HTTP handler set.
type Server struct {
	svc *service.Service
	log *slog.Logger
}

// New creates a Server.
func New(svc *service.Service, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{svc: svc, log: log}
}

// Handler returns the routed http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	cfg := s.svc.Config()
	sub := cfg.SubPrefix
	admin := cfg.AdminPrefix

	mux.HandleFunc("GET "+sub+"/{name}", s.handleSub)
	mux.HandleFunc("GET "+sub+"/all", s.handleSubAll)
	// Unguessable URLs: /sub/<uuid>/<name> and /sub/<uuid>/all. The old paths
	// remain available for existing clients.
	mux.HandleFunc("GET "+sub+"/{uuid}/{name}", s.handleSubWithUUID)
	mux.HandleFunc("GET "+sub+"/{uuid}/all", s.handleSubAllWithUUID)

	mux.HandleFunc("GET "+admin+"/v1/subscriptions", s.authed(s.handleSubs))
	mux.HandleFunc("GET "+admin+"/v1/subscriptions/{name}", s.authed(s.handleSubMeta))
	mux.HandleFunc("GET "+admin+"/v1/providers", s.authed(s.handleProviders))
	mux.HandleFunc("POST "+admin+"/v1/refresh", s.authedHeader(s.handleRefresh))
	mux.HandleFunc("POST "+admin+"/v1/uuid/rotate", s.authedHeader(s.handleRotateUUID))
	mux.HandleFunc("POST "+admin+"/v1/uuid/rotate/{name}", s.authedHeader(s.handleRotateSubUUID))
	mux.HandleFunc("GET "+admin+"/v1/automatch", s.authed(s.handleAutoPairs))
	mux.HandleFunc("DELETE "+admin+"/v1/automatch/{name}", s.authedHeader(s.handleRemoveAutoPair))
	mux.HandleFunc("GET /healthz", s.handleHealth)
	// Non-sensitive route prefixes so the static panel can build URLs.
	mux.HandleFunc("GET /_config", s.handlePublicConfig)
	// Stateless QR renderer for subscription URLs (including ?token=).
	mux.HandleFunc("GET /qr", s.handleQR)

	// Built-in read-only dashboard (static, no server-side template rendering).
	if assets, err := fs.Sub(webui.Files, "static"); err == nil {
		mux.Handle("GET /", http.FileServerFS(assets))
	}
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// --- auth ---

// tokenFromHeader extracts a token from Authorization: Bearer.
func tokenFromHeader(r *http.Request) (token string, present bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return strings.TrimSpace(parts[1]), true
	}
	// A non-Bearer Authorization header is treated as a wrong credential.
	return "", true
}

// tokenFromQuery extracts a token from ?token=.
func tokenFromQuery(r *http.Request) (token string, present bool) {
	q := r.URL.Query()
	if !q.Has("token") {
		return "", false
	}
	return q.Get("token"), true
}

// authorized checks the configured token in constant time. When no token is
// configured every request is allowed.
func (s *Server) authorized(r *http.Request) bool {
	return s.check(r, true)
}

// check compares the configured token. allowQuery controls whether ?token= is
// accepted (only for subscription endpoints; management endpoints require the
// Authorization header so tokens do not end up in logs or Referer headers).
func (s *Server) check(r *http.Request, allowQuery bool) bool {
	want := s.svc.Config().Token
	if want == "" {
		return true
	}
	got, present := tokenFromHeader(r)
	if !present && allowQuery {
		got, present = tokenFromQuery(r)
	}
	if !present || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// authed wraps a management handler with token auth (header or query).
func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			s.unauthorized(w)
			return
		}
		next(w, r)
	}
}

// authedHeader wraps a management handler that only accepts the Authorization
// header (state-changing endpoints).
func (s *Server) authedHeader(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.check(r, false) {
			s.unauthorized(w)
			return
		}
		next(w, r)
	}
}

func (s *Server) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="v2sub"`)
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未授权：缺少或错误的访问令牌"})
}

// --- subscriptions ---

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func validName(name string) bool {
	return nameRe.MatchString(name)
}

func isValidFormat(f string) bool {
	return f == "base64" || f == "json"
}

// requestedFormat resolves the format from ?format= then subscription/config default.
func (s *Server) requestedFormat(r *http.Request, subFormat string) (string, error) {
	if q := r.URL.Query(); q.Has("format") {
		f := strings.ToLower(strings.TrimSpace(q.Get("format")))
		if !isValidFormat(f) {
			return "", fmt.Errorf("format 只能是 base64 或 json")
		}
		return f, nil
	}
	if subFormat != "" {
		return subFormat, nil
	}
	return "base64", nil
}

func (s *Server) handleSub(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// /sub/<all-uuid> is the combined subscription (the UUID form of /sub/all).
	if subtle.ConstantTimeCompare([]byte(name), []byte(s.svc.AllUUID())) == 1 {
		s.handleSubAllRender(w, r)
		return
	}
	s.handleSubNamed(w, r, name)
}

// handleSubWithUUID serves /sub/<uuid>/<name>. A wrong UUID is indistinguishable
// from an unknown subscription, so it returns 404 without revealing anything.
func (s *Server) handleSubWithUUID(w http.ResponseWriter, r *http.Request) {
	// Each subscription has its own UUID; a UUID for another subscription must
	// not unlock this one.
	if subtle.ConstantTimeCompare([]byte(r.PathValue("uuid")), []byte(s.svc.SubUUID(r.PathValue("name")))) != 1 {
		http.NotFound(w, r)
		return
	}
	s.handleSubNamed(w, r, r.PathValue("name"))
}

func (s *Server) handleSubNamed(w http.ResponseWriter, r *http.Request, name string) {
	// /sub/all is registered separately; Go's ServeMux prefers the literal.
	if !validName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法的订阅名：只允许 [A-Za-z0-9._-]"})
		return
	}
	if !s.authorized(r) {
		s.unauthorized(w)
		return
	}
	format, err := s.requestedFormat(r, "")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	st, ok := s.svc.Subscription(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "未知的订阅: " + name})
		return
	}
	if st.Format != "" && !r.URL.Query().Has("format") {
		format = st.Format
	}
	if !st.Available {
		resp := map[string]any{"error": "订阅当前不可用", "name": name, "reason": st.Error}
		if st.ErrorKind != "" {
			resp["error_kind"] = st.ErrorKind
		}
		writeJSON(w, http.StatusServiceUnavailable, resp)
		return
	}

	etag := fmt.Sprintf(`"%s"`, st.ContentHash[:min(16, len(st.ContentHash))])
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	setLastModified(w, st.UpdatedAt)

	if format == "json" {
		writeJSON(w, http.StatusOK, subscriptionJSON(st))
		return
	}
	sub := sharelink.EncodeSubscription([]string{st.Link})
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Profile-Update-Interval", strconv.Itoa(int(s.svc.Config().RefreshInterval.Duration/time.Hour)))
	_, _ = w.Write([]byte(sub))
}

func subscriptionJSON(st service.SubState) map[string]any {
	n := st.Node
	out := map[string]any{
		"name":         st.Name,
		"provider":     st.Provider,
		"port":         st.Port,
		"ip":           st.IP,
		"version":      st.Version,
		"updated_at":   st.UpdatedAt,
		"content_hash": st.ContentHash,
		"link":         st.Link,
		"client":       n,
	}
	if st.Key != "" {
		out["key"] = st.Key
	}
	return out
}

func (s *Server) handleSubAll(w http.ResponseWriter, r *http.Request) {
	s.handleSubAllRender(w, r)
}

// handleSubAllWithUUID serves /sub/<uuid>/all.
func (s *Server) handleSubAllWithUUID(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("uuid")), []byte(s.svc.AllUUID())) != 1 {
		http.NotFound(w, r)
		return
	}
	s.handleSubAllRender(w, r)
}

func (s *Server) handleSubAllRender(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.unauthorized(w)
		return
	}
	format, err := s.requestedFormat(r, "")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	subs := s.svc.Subscriptions()
	var links []string
	var items []map[string]any
	var hashParts []string
	var latest time.Time
	for _, st := range subs {
		if !st.Available {
			continue
		}
		links = append(links, st.Link)
		items = append(items, subscriptionJSON(st))
		hashParts = append(hashParts, st.Name+":"+st.ContentHash)
		if st.UpdatedAt.After(latest) {
			latest = st.UpdatedAt
		}
	}
	if len(links) == 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "当前没有可用的订阅"})
		return
	}
	sum := sharelink.HashHex(strings.Join(hashParts, "|"))
	etag := `"` + sum[:16] + `"`
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	setLastModified(w, latest)
	if format == "json" {
		writeJSON(w, http.StatusOK, items)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(sharelink.EncodeSubscription(links)))
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		p = strings.TrimPrefix(p, "W/")
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}

func setLastModified(w http.ResponseWriter, t time.Time) {
	if t.IsZero() {
		return
	}
	w.Header().Set("Last-Modified", t.UTC().Format(http.TimeFormat))
}

// --- management API ---

func (s *Server) handleSubs(w http.ResponseWriter, r *http.Request) {
	subs := s.svc.Subscriptions()
	// Never leak share links from the metadata endpoint.
	out := make([]map[string]any, 0, len(subs))
	allUUID := s.svc.AllUUID()
	for _, st := range subs {
		m := subMeta(st)
		// Per-subscription UUID plus the all-link UUID let the dashboard build
		// isolated, unguessable URLs.
		m["uuid"] = st.UUID
		if allUUID != "" {
			m["all_uuid"] = allUUID
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

func subMeta(st service.SubState) map[string]any {
	m := map[string]any{
		"name":       st.Name,
		"provider":   st.Provider,
		"available":  st.Available,
		"stale":      st.Stale,
		"version":    st.Version,
		"format":     st.Format,
		"updated_at": st.UpdatedAt,
	}
	if st.Available {
		m["port"] = st.Port
		if st.IP != "" {
			m["ip"] = st.IP
		}
	}
	if st.Error != "" {
		m["error"] = st.Error
	}
	if st.ErrorKind != "" {
		m["error_kind"] = st.ErrorKind
	}
	return m
}

func (s *Server) handleSubMeta(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法的订阅名"})
		return
	}
	st, ok := s.svc.Subscription(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "未知的订阅: " + name})
		return
	}
	m := subMeta(st)
	m["uuid"] = st.UUID
	if allUUID := s.svc.AllUUID(); allUUID != "" {
		m["all_uuid"] = allUUID
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleAutoPairs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.AutoPairs())
}

func (s *Server) handleRemoveAutoPair(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.svc.RemoveAutoPair(name) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "未知的自动匹配项: " + name})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed", "name": name})
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Providers())
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	s.svc.Refresh(ctx, true)
	h := s.svc.Health()
	status := http.StatusOK
	if h.Status != "ok" {
		// Refresh completed but at least one provider failed; report partial
		// failure with 207-like semantics using 200 + degraded body is simpler
		// and keeps clients from treating an old-snapshot refresh as fatal.
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"status":              h.Status,
		"last_refresh_at":     h.LastRefreshAt,
		"last_error":          h.LastError,
		"providers":           s.svc.Providers(),
		"v2ray":               h.V2Ray,
		"config_reloaded_at":  h.ConfigReloadedAt,
		"config_reload_error": h.ConfigReloadErr,
	})
}

func (s *Server) handlePublicConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.svc.Config()
	writeJSON(w, http.StatusOK, map[string]any{
		"admin_prefix": cfg.AdminPrefix,
		"sub_prefix":   cfg.SubPrefix,
		"auto_match":   cfg.AutoMatch,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	h := s.svc.Health()
	status := http.StatusOK
	if h.LastRefreshAt.IsZero() {
		status = http.StatusServiceUnavailable
		h.Status = "starting"
	}
	writeJSON(w, status, h)
}

// handleRotateUUID rotates all subscription UUIDs and the all-link UUID. It is
// a state change, so it only accepts the Authorization header (never ?token=).
func (s *Server) handleRotateUUID(w http.ResponseWriter, r *http.Request) {
	uuid, err := s.svc.RotateAllUUIDs()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "重置 UUID 失败: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"all_uuid": uuid, "uuid": uuid})
}

// handleRotateSubUUID rotates a single subscription's UUID; other links stay valid.
func (s *Server) handleRotateSubUUID(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	uuid, err := s.svc.RotateSubUUID(name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name, "uuid": uuid})
}

// maxQRText bounds the QR endpoint input so an arbitrary query cannot make the
// server encode an unbounded payload. A subscription URL with a token is far
// below this limit.
const maxQRText = 2048

// handleQR renders a PNG QR code for the given text. It is stateless and needs
// no token: it only encodes whatever the caller already knows. The panel uses
// it to show a scannable subscription URL (which may contain ?token=).
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("text")
	if text == "" {
		http.Error(w, "缺少 text 参数", http.StatusBadRequest)
		return
	}
	if len(text) > maxQRText {
		http.Error(w, fmt.Sprintf("text 过长（上限 %d 字节）", maxQRText), http.StatusBadRequest)
		return
	}
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		http.Error(w, "二维码生成失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	code.Scale = 6 // ~6px per module, readable from the panel
	w.Header().Set("Content-Type", "image/png")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(code.PNG())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
