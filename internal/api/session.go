package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/authn/panelauth"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

const (
	apiSessionCookie    = "__Host-qcontrolhub_api_session"
	apiDevSessionCookie = "qcontrolhub_api_session_dev"
	csrfHeader          = "X-QControlHub-CSRF"
)

type apiSession struct {
	CSRF          string
	ExpiresAt     time.Time
	Role          core.Role
	UserID        string
	ConfigOwnerID string
	Username      string
	Permissions   []core.Permission
	EnvironmentID string
	AuthRevision  int64
}

func (session apiSession) samePrincipal(other apiSession) bool {
	return session.UserID == other.UserID && session.AuthRevision == other.AuthRevision &&
		session.EnvironmentID == other.EnvironmentID && session.ConfigOwnerID == other.ConfigOwnerID &&
		session.Role == other.Role
}

type validatedSessionKey struct{}
type missingSession struct{}

func sessionTTL(value time.Duration) time.Duration {
	if value <= 0 {
		return 12 * time.Hour
	}
	if value < 5*time.Minute {
		return 5 * time.Minute
	}
	return value
}

func (s *Server) cookieName() string {
	if s.secureTransport {
		return apiSessionCookie
	}
	return apiDevSessionCookie
}

func (s *Server) login(w http.ResponseWriter, request *http.Request) {
	if !s.sameOrigin(request) {
		writeError(w, http.StatusForbidden, "cross-site login request rejected")
		return
	}
	key := authn.ClientIP(request, s.trustedProxies)
	now := time.Now().UTC()
	if delay := s.adminLimiter.RetryAfter(key, now); delay > 0 {
		writeRateLimitError(w, delay, "too many authentication failures")
		return
	}
	var input struct {
		Username string `json:"username"`
		Token    string `json:"token"`
	}
	if err := decodeJSON(w, request, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	username := strings.TrimSpace(input.Username)
	// Database passwords are opaque UTF-8 bytes, just as on create/reset.
	// Whitespace tolerance belongs only to the legacy environment-token path.
	secret := input.Token
	role, ok := core.Role(""), false
	permissions := []core.Permission(nil)
	userID := ""
	configOwnerID := ""
	var authRevision int64
	var environmentID string
	var loginLookupErr error
	if username != "" && secret != "" && s.store != nil {
		user, hash, lookupErr := s.store.UserForLogin(request.Context(), strings.ToLower(username))
		if lookupErr == nil {
			if panelauth.CheckPassword(hash, secret) {
				role, ok, userID, permissions = user.Role, true, user.ID, user.Permissions
				configOwnerID = user.ID
				authRevision = user.AuthRevision
				username = user.Username
			}
		} else if errors.Is(lookupErr, store.ErrNotFound) {
			// An unknown username must pay the same bcrypt cost as a wrong
			// password so logins cannot be timed to enumerate valid users.
			panelauth.CheckPasswordDummy(secret)
		} else {
			loginLookupErr = fmt.Errorf("lookup database account for login: %w", lookupErr)
		}
	}
	// Keep the environment token as a break-glass administrator credential.
	// It remains compatible with existing installations while durable users
	// provide named access for day-to-day panel work.
	if !ok && (username == "" || strings.EqualFold(username, "admin")) {
		if principal, found := s.principalForToken(strings.TrimSpace(secret)); found {
			role, ok, permissions = principal.Role, true, principal.Permissions
			configOwnerID = principal.ConfigOwnerID
			environmentID = environmentCreatorID(sha256.Sum256([]byte(strings.TrimSpace(secret))))
		}
	}
	if ok && loginLookupErr != nil {
		slog.Error("database account lookup failed during environment-token login", "error", loginLookupErr)
	}
	if !ok {
		if loginLookupErr != nil {
			// Infrastructure failures must be diagnosable and must not consume
			// the credential-failure budget. The response contains no DB detail.
			writeInternalError(w, loginLookupErr)
			return
		}
		s.adminLimiter.Failure(key, now)
		writeError(w, http.StatusUnauthorized, "invalid admin token")
		return
	}
	s.adminLimiter.Success(key)
	token, err := core.NewToken()
	if err != nil {
		writeInternalError(w, err)
		return
	}
	csrf, err := core.NewToken()
	if err != nil {
		writeInternalError(w, err)
		return
	}
	// Finish potentially slow database reads before retiring a live cookie.
	loginCtx := store.WithConfigScope(request.Context(), configOwnerID, role == core.RoleAdmin)
	appearance := s.sessionAppearance(loginCtx)
	if userID != "" {
		// Password verification can overlap a reset or disable. Do not issue
		// a successful login for a revision that is already obsolete.
		err := s.store.RecordUserLogin(request.Context(), userID, authRevision)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid admin token")
			return
		}
		if err != nil {
			writeInternalError(w, err)
			return
		}
	}
	if request.Context().Err() != nil {
		return
	}
	now = time.Now().UTC()
	expires := now.Add(s.sessionTTL)
	value := apiSession{
		CSRF: csrf, ExpiresAt: expires, Role: role, UserID: userID, ConfigOwnerID: configOwnerID,
		Username: username, Permissions: append([]core.Permission(nil), permissions...),
		AuthRevision: authRevision, EnvironmentID: environmentID,
	}
	cookies := request.CookiesNamed(s.cookieName())
	s.sessionsMu.Lock()
	s.pruneSessionsLocked(now)
	// A second login form in this browser may have opened before the first
	// login completed. Rotate the cookie, but keep live tabs bound to this
	// browser only when the freshly authenticated principal is unchanged.
	previousToken := s.browserTokenLocked(cookies)
	if previous, found := s.sessions[previousToken]; found && previous.samePrincipal(value) {
		value.CSRF = previous.CSRF
		delete(s.sessions, previousToken)
	}
	s.sessions[token] = value
	s.sessionsMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: token, Path: "/", Expires: expires,
		MaxAge: int(s.sessionTTL.Seconds()), HttpOnly: true, Secure: s.secureTransport,
		SameSite: http.SameSiteStrictMode,
	})
	auditRequest := request.WithContext(context.WithValue(loginCtx, validatedSessionKey{}, value))
	s.recordAudit(auditRequest, "login.succeeded", "", string(role))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.sessionResponse(value, appearance))
}

func (s *Server) session(w http.ResponseWriter, request *http.Request) {
	if _, legacy := s.principalForToken(bearerToken(request)); !legacy && strings.HasPrefix(bearerToken(request), "qch_key_") {
		writeError(w, 401, "API Key 不能用于浏览器登录")
		return
	}
	var valid bool
	request, valid = s.validateSession(w, request)
	if !valid {
		return
	}
	value, ok := s.sessionForRequest(request)
	if !ok {
		writeError(w, http.StatusUnauthorized, "session expired")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := store.WithConfigScope(request.Context(), value.ConfigOwnerID, value.Role == core.RoleAdmin)
	writeJSON(w, http.StatusOK, s.sessionResponse(value, s.sessionAppearance(ctx)))
}

func (s *Server) sessionAppearance(ctx context.Context) core.PanelSettings {
	// All signed-in viewers need these two presentation settings, without
	// gaining access to the rest of the account's panel settings.
	appearance := core.DefaultPanelSettings()
	if s.store != nil {
		if saved, err := s.store.PanelSettings(ctx); err == nil {
			appearance = saved
		} else {
			slog.WarnContext(ctx, "session appearance unavailable", "error", err)
		}
	}
	return appearance
}

func (s *Server) sessionResponse(value apiSession, appearance core.PanelSettings) sessionInfo {
	authType := "environment_token"
	if value.UserID != "" {
		authType = "database_account"
	}
	return sessionInfo{
		Role: value.Role, UserID: value.UserID, WorkspaceID: value.ConfigOwnerID,
		Username: value.Username, Permissions: value.Permissions, CSRF: value.CSRF, ExpiresAt: value.ExpiresAt,
		PreferenceID: store.NodeOrderAccount(value.ConfigOwnerID), AuthType: authType,
		TokenAdminAvailable: s.tokenAdministratorAvailable(), TimeZone: appearance.TimeZone, TimeDisplay: appearance.TimeDisplay,
	}
}

type sessionInfo struct {
	Role                core.Role         `json:"role"`
	UserID              string            `json:"user_id"`
	WorkspaceID         string            `json:"workspace_id"`
	Username            string            `json:"username"`
	Permissions         []core.Permission `json:"permissions"`
	CSRF                string            `json:"csrf_token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	PreferenceID        string            `json:"preference_id"`
	AuthType            string            `json:"auth_type"`
	TokenAdminAvailable bool              `json:"token_admin_available"`
	TimeZone            string            `json:"time_zone"`
	TimeDisplay         string            `json:"time_display"`
}

func (s *Server) logout(w http.ResponseWriter, request *http.Request) {
	if _, ok := s.requireCSRF(w, request); !ok {
		return
	}
	cookies := request.CookiesNamed(s.cookieName())
	s.sessionsMu.Lock()
	s.pruneSessionsLocked(time.Now().UTC())
	delete(s.sessions, s.browserTokenLocked(cookies))
	s.sessionsMu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secureTransport, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sessionForRequest(request *http.Request) (apiSession, bool) {
	switch value := request.Context().Value(validatedSessionKey{}).(type) {
	case apiSession:
		return value, true
	case missingSession:
		return apiSession{}, false
	}
	if bearerToken(request) != "" {
		return apiSession{}, false
	}
	cookies := request.CookiesNamed(s.cookieName())
	if len(cookies) == 0 {
		return apiSession{}, false
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	s.pruneSessionsLocked(time.Now().UTC())
	value, ok := s.sessions[s.browserTokenLocked(cookies)]
	return value, ok
}

// Call with sessionsMu held after pruning. Browsers may send a stale cookie
// from a more specific path first. Never guess between distinct live cookies.
func (s *Server) browserTokenLocked(cookies []*http.Cookie) string {
	var token string
	for _, cookie := range cookies {
		if _, ok := s.sessions[cookie.Value]; !ok {
			continue
		}
		if token != "" && token != cookie.Value {
			return ""
		}
		token = cookie.Value
	}
	return token
}

func (s *Server) validateSession(w http.ResponseWriter, request *http.Request) (*http.Request, bool) {
	if bearerToken(request) != "" {
		return s.authenticateAPIKey(w, request)
	}
	value, ok := s.sessionForRequest(request)
	if !ok {
		// Keep a miss for the rest of this request. An ambiguous cookie pair
		// must not resolve to one account if the other logs out mid-request.
		ctx := context.WithValue(request.Context(), validatedSessionKey{}, missingSession{})
		return request.WithContext(ctx), true
	}
	// Optional on reads for compatibility with API clients. The browser sends
	// this on every request so an old tab cannot render a new cookie's account.
	if request.Header.Get(csrfHeader) != "" &&
		(request.Method == http.MethodGet || request.Method == http.MethodHead) &&
		!constantEqual(request.Header.Get(csrfHeader), value.CSRF) {
		writeError(w, http.StatusUnauthorized, "session changed")
		return request, false
	}
	if value.UserID == "" || s.store == nil {
		return request, true
	}
	user, err := s.store.UserForSession(request.Context(), value.UserID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		if readOnlyMethod(request.Method) {
			writeCoreLogReadError(w, request, err)
		} else {
			writeInternalError(w, err)
		}
		return request, false
	}
	if err != nil || user.AuthRevision != value.AuthRevision {
		s.revokeUserSessionsThrough(value.UserID, value.AuthRevision)
		writeError(w, http.StatusUnauthorized, "session expired")
		return request, false
	}
	value.Role, value.Permissions, value.Username = user.Role, user.Permissions, user.Username
	return request.WithContext(context.WithValue(request.Context(), validatedSessionKey{}, value)), true
}

func (s *Server) pruneSessionsLocked(now time.Time) {
	for key, value := range s.sessions {
		if !value.ExpiresAt.After(now) {
			delete(s.sessions, key)
		}
	}
}

func (s *Server) sessionRole(request *http.Request) (core.Role, bool) {
	if value, ok := request.Context().Value(validatedSessionKey{}).(apiSession); ok {
		return value.Role, true
	}
	if token := bearerToken(request); token != "" {
		return s.roleForToken(token)
	}
	value, ok := s.sessionForRequest(request)
	return value.Role, ok
}

func (s *Server) sessionPermissions(request *http.Request) ([]core.Permission, bool) {
	if value, ok := request.Context().Value(validatedSessionKey{}).(apiSession); ok {
		return value.Permissions, true
	}
	if token := bearerToken(request); token != "" {
		principal, ok := s.principalForToken(token)
		return principal.Permissions, ok
	}
	value, ok := s.sessionForRequest(request)
	return value.Permissions, ok
}

func (s *Server) sessionUserID(request *http.Request) string {
	if value, ok := request.Context().Value(validatedSessionKey{}).(apiSession); ok {
		return value.UserID
	}
	if bearerToken(request) != "" {
		return ""
	}
	value, ok := s.sessionForRequest(request)
	if !ok {
		return ""
	}
	return value.UserID
}

func (s *Server) configOwnerID(request *http.Request) string {
	if value, ok := request.Context().Value(validatedSessionKey{}).(apiSession); ok {
		return value.ConfigOwnerID
	}
	if token := bearerToken(request); token != "" {
		principal, _ := s.principalForToken(token)
		if principal.ConfigOwnerID == "" && principal.Role != core.RoleAdmin {
			return tokenConfigOwnerID(token)
		}
		return principal.ConfigOwnerID
	}
	value, _ := s.sessionForRequest(request)
	if value.UserID != "" {
		return value.UserID
	}
	if value.ConfigOwnerID != "" || value.Role == core.RoleAdmin {
		return value.ConfigOwnerID
	}
	// A principal without a durable identity must never inherit legacy data.
	return "unassigned"
}

// An old poll or delayed account update must never evict a newer login.
func (s *Server) revokeUserSessionsThrough(userID string, revision int64) {
	if userID == "" {
		return
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	for token, session := range s.sessions {
		if session.UserID == userID && session.AuthRevision <= revision {
			delete(s.sessions, token)
		}
	}
}

func (s *Server) requireCSRF(w http.ResponseWriter, request *http.Request) (core.Role, bool) {
	role, ok := s.sessionRole(request)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return "", false
	}
	if bearerToken(request) != "" {
		return role, true
	}
	value, ok := s.sessionForRequest(request)
	if !ok || !constantEqual(request.Header.Get(csrfHeader), value.CSRF) {
		writeError(w, http.StatusForbidden, "missing or invalid CSRF token")
		return "", false
	}
	return role, true
}

func constantEqual(actual, expected string) bool {
	if actual == "" || expected == "" || len(actual) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) == 1
}

func (s *Server) sameOrigin(request *http.Request) bool {
	origin := strings.TrimSpace(request.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if _, allowed := s.allowedOrigins[origin]; allowed {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	expectedScheme := request.URL.Scheme
	if expectedScheme == "" {
		if s.secureTransport {
			expectedScheme = "https"
		} else {
			expectedScheme = "http"
		}
	}
	return strings.EqualFold(parsed.Scheme, expectedScheme) && strings.EqualFold(parsed.Host, request.Host)
}

func (s *Server) recordAudit(request *http.Request, action, target, detail string) {
	if s.store == nil && s.auditWriter == nil {
		return
	}
	s.recordAuditEntries(request, []core.AuditLogEntry{s.auditEntry(request, action, target, detail)})
}

func (s *Server) recordAuditEntries(request *http.Request, entries []core.AuditLogEntry) {
	write := func(ctx context.Context) {
		if s.auditWriter != nil {
			for _, entry := range entries {
				_ = s.auditWriter(ctx, entry)
			}
			return
		}
		_ = s.store.RecordAuditEntries(ctx, entries)
	}
	if store.UsesSingleConnection(request.Context()) {
		write(request.Context())
		return
	}
	// Preserve the authenticated account even after its HTTP request ends.
	auditContext := context.WithoutCancel(request.Context())
	go func() {
		ctx, cancel := context.WithTimeout(auditContext, 2*time.Second)
		defer cancel()
		write(ctx)
	}()
}

func (s *Server) auditEntry(request *http.Request, action, target, detail string) core.AuditLogEntry {
	role, _ := s.sessionRole(request)
	actor := string(role)
	if value, ok := s.sessionForRequest(request); ok && value.Username != "" {
		actor = value.Username
	}
	if actor == "" {
		actor = "api"
	}
	remoteIP := authn.ClientIP(request, s.trustedProxies)
	if k, ok := requestAPIKey(request); ok {
		actor = "key:" + k.ID
		detail = "creator=" + k.CreatorType + ":" + k.CreatorID + " " + detail
	}
	return core.AuditLogEntry{Actor: actor, Action: action, Target: target, Detail: detail, RemoteIP: remoteIP}
}

func (s *Server) writeAudit(ctx context.Context, entry core.AuditLogEntry) error {
	if s.auditWriter != nil {
		return s.auditWriter(ctx, entry)
	}
	if s.store == nil {
		return errors.New("audit store unavailable")
	}
	return s.store.RecordAudit(ctx, entry)
}

func (s *Server) recordAuditSync(request *http.Request, action, target, detail string) error {
	if s.store == nil && s.auditWriter == nil {
		return errors.New("audit store unavailable")
	}
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
	defer cancel()
	return s.writeAudit(ctx, s.auditEntry(request, action, target, detail))
}
