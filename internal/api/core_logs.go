package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

const coreLogReadTimeout = 12 * time.Second

// Include authentication, pool acquisition and row reads in the same deadline.
// The browser's longer deadline also bounds transfer and JSON parsing.
func coreLogReadDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), coreLogReadTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func writeCoreLogReadError(w http.ResponseWriter, r *http.Request, err error) {
	if writeCanceledRead(w, r, err) {
		return
	}
	if r.Context().Err() == context.DeadlineExceeded {
		requestID, _ := core.NewID("req")
		w.Header().Set("X-Request-ID", requestID)
		detail := safeInternalDiagnostic(err)
		slog.Error("HTTP read failed", "request_id", requestID, "method", r.Method, "route", r.Pattern, "resource", r.URL.EscapedPath(), "stage", "data_read", "status", 504, "error", detail)
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "读取超时，请重试。", "detail": detail, "stage": "data_read", "code": "read_timeout", "request_id": requestID, "failure_retention": "not_required"})
		return
	}
	writeStoreError(w, err)
}

func writeCanceledRead(w http.ResponseWriter, r *http.Request, err error) bool {
	// A canceled dependency alone is not proof that the caller left the view.
	// A server deadline remains a timeout, and write outcomes remain uncertain.
	if readOnlyMethod(r.Method) && errors.Is(r.Context().Err(), context.Canceled) && errors.Is(err, context.Canceled) {
		requestID, _ := core.NewID("req")
		w.Header().Set("X-Request-ID", requestID)
		writeJSON(w, 499, map[string]string{"error": "读取已取消。", "code": "request_canceled", "stage": "data_read", "request_id": requestID, "failure_retention": "not_required"})
		return true
	}
	return false
}

func (s *Server) listCoreLogs(w http.ResponseWriter, request *http.Request) {
	values := request.URL.Query()
	query := store.CoreLogQuery{
		AgentID:    strings.TrimSpace(values.Get("agent_id")),
		InstanceID: strings.TrimSpace(values.Get("instance_id")),
		UserID:     strings.TrimSpace(values.Get("user_id")),
		Level:      strings.TrimSpace(values.Get("level")),
		Search:     strings.TrimSpace(values.Get("q")),
		Limit:      1000,
	}
	validUser := query.UserID == "" || (strings.HasPrefix(query.UserID, "usr_") && validAgentID("agt_"+strings.TrimPrefix(query.UserID, "usr_")))
	if (query.InstanceID != "" && query.InstanceID != "main" && !core.ValidAgentShareID(query.InstanceID)) || !validUser || (query.AgentID != "" && !validAgentID(query.AgentID)) {
		writeError(w, http.StatusBadRequest, "invalid log resource filter")
		return
	}
	if raw := strings.TrimSpace(values.Get("engine")); raw != "" {
		engine, err := core.ParseEngine(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid engine filter")
			return
		}
		query.Engine = engine
	}
	if query.Level != "" && query.Level != "debug" && query.Level != "info" && query.Level != "warning" && query.Level != "error" && query.Level != "critical" {
		writeError(w, http.StatusBadRequest, "invalid level filter")
		return
	}
	if raw := strings.TrimSpace(values.Get("before")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 {
			writeError(w, http.StatusBadRequest, "before must be a positive integer")
			return
		}
		query.Before = parsed
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 2000 {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and 2000 per engine")
			return
		}
		query.Limit = parsed
	}
	entries, err := s.store.ListCoreLogs(request.Context(), query)
	if err != nil {
		writeCoreLogReadError(w, request, err)
		return
	}
	// Check a compact digest of the freshly authorized and sanitized window
	// before serializing it. The actual HTTP validator remains byte-compatible.
	scope := request.URL.RawQuery + "\x00" + request.Header.Get("Authorization") + request.Header.Get("Cookie") + "\x00"
	condition := request.Header.Get("If-None-Match")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Vary", "Cookie, Authorization")
	if condition != "" {
		if tag := s.coreLogValidators.lookup(condition, scope, entries); tag != "" {
			w.Header().Set("ETag", tag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	payload, err := json.Marshal(entries)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	payload = append(payload, '\n')
	digest := sha256.New()
	_, _ = digest.Write([]byte(scope))
	_, _ = digest.Write(payload)
	etag := `W/"` + hex.EncodeToString(digest.Sum(nil)) + `"`
	w.Header().Set("ETag", etag)
	if coreLogETagMatches(condition, etag) {
		// Only warm validators for windows that actually get polled. A new
		// window (including a changed response) pays no second full hash.
		s.coreLogValidators.remember(etag, scope, entries)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

// Fixed slots store only hashes, never credentials, messages or user records.
// A slot collision just takes the regular JSON path (including after restart).
type coreLogValidators struct {
	sync.Mutex
	slots [256]coreLogValidator
}

type coreLogValidator struct {
	fingerprint [sha256.Size]byte
	tag         string
	count       int
	first, last int64
}

func (v *coreLogValidators) lookup(condition, scope string, entries []core.CoreLogEntry) string {
	if len(entries) == 0 {
		return ""
	}
	v.Lock()
	entry := v.slots[byte(entries[0].ID)]
	v.Unlock()
	if entry.count != len(entries) || entry.first != entries[0].ID || entry.last != entries[len(entries)-1].ID || !coreLogETagMatches(condition, entry.tag) {
		return ""
	}
	if entry.fingerprint == coreLogFingerprint(scope, entries) {
		return entry.tag
	}
	return ""
}

func (v *coreLogValidators) remember(tag, scope string, entries []core.CoreLogEntry) {
	if len(entries) == 0 {
		return
	}
	entry := coreLogValidator{tag: tag, count: len(entries), first: entries[0].ID, last: entries[len(entries)-1].ID, fingerprint: coreLogFingerprint(scope, entries)}
	v.Lock()
	v.slots[byte(entry.first)] = entry
	v.Unlock()
}

func coreLogFingerprint(scope string, entries []core.CoreLogEntry) [sha256.Size]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(scope))
	// PostgreSQL text does not contain NUL. Delimit all fields and include
	// offsets, row order and both timestamps; a last-ID watermark is unsafe.
	buf := make([]byte, 0, core.MaxCoreLogMessageBytes+512)
	for _, entry := range entries {
		buf = strconv.AppendInt(buf[:0], entry.ID, 10)
		for _, field := range []string{entry.AgentID, entry.InstanceID, entry.Service, entry.OwnerID, string(entry.Engine), entry.Level, entry.Message} {
			buf = append(buf, 0)
			buf = append(buf, field...)
		}
		buf = entry.LoggedAt.AppendFormat(append(buf, 0), time.RFC3339Nano)
		buf = entry.ReceivedAt.AppendFormat(append(buf, 0), time.RFC3339Nano)
		_, _ = h.Write(append(buf, 0))
	}
	var key [sha256.Size]byte
	h.Sum(key[:0])
	return key
}

func coreLogETagMatches(condition, etag string) bool {
	// Generated tags contain only a SHA-256 hexadecimal digest, so a comma
	// cannot be part of a matching tag. GET uses weak comparison (RFC 9110).
	for _, candidate := range strings.Split(condition, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}

func (s *Server) listCoreLogSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.store.ListCoreLogSources(r.Context())
	if err != nil {
		writeCoreLogReadError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, sources)
}
