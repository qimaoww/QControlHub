package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/authn/panelauth"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Server) listUsers(w http.ResponseWriter, request *http.Request) {
	if s.store == nil {
		writeInternalError(w, errors.New("user store is unavailable"))
		return
	}
	users, err := s.store.ListUsers(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) createUser(w http.ResponseWriter, request *http.Request) {
	if s.store == nil {
		writeInternalError(w, errors.New("user store is unavailable"))
		return
	}
	var input core.UserRequest
	if err := decodeJSON(w, request, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateUserRequest(&input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Validate names here. The store validates the final role/permission pair;
	// an administrator's returned AllPermissions list is a valid API input.
	normalizedPermissions := core.NormalizePermissions(input.Permissions)
	if len(normalizedPermissions) != len(input.Permissions) {
		writeError(w, http.StatusBadRequest, "invalid user permission")
		return
	}
	input.Permissions = normalizedPermissions
	if input.Role == core.RoleAdmin {
		input.Permissions = core.AllPermissions()
	}
	hash, err := panelauth.HashPassword(input.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	user, err := s.store.CreateUser(request.Context(), input, hash)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "user.created", user.ID, user.Username+" "+string(user.Role))
	writeJSON(w, http.StatusCreated, user)
}

func (s *Server) updateUser(w http.ResponseWriter, request *http.Request) {
	if s.store == nil {
		writeInternalError(w, errors.New("user store is unavailable"))
		return
	}
	var input core.UserUpdate
	if err := decodeJSON(w, request, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if input.DisplayName == nil && input.Role == nil && input.Password == nil && input.Disabled == nil && input.Permissions == nil {
		writeError(w, http.StatusBadRequest, "at least one user field must be provided")
		return
	}
	if input.Role != nil && !input.Role.Valid() {
		writeError(w, http.StatusBadRequest, "invalid user role")
		return
	}
	if input.Permissions != nil {
		// Role may be omitted on a partial update. Check membership here and
		// let the store check the resulting role against the locked row.
		normalized := core.NormalizePermissions(*input.Permissions)
		if len(normalized) != len(*input.Permissions) {
			writeError(w, http.StatusBadRequest, "invalid user permission")
			return
		}
		if input.Role != nil && *input.Role == core.RoleAdmin {
			normalized = core.AllPermissions()
		}
		input.Permissions = &normalized
	}
	if input.DisplayName != nil && utf8.RuneCountInString(strings.TrimSpace(*input.DisplayName)) > 100 {
		writeError(w, http.StatusBadRequest, "display name must be at most 100 characters")
		return
	}
	if _, key := requestAPIKey(request); key && (input.Password != nil || input.Role != nil || request.PathValue("id") == s.sessionUserID(request)) {
		writeError(w, 403, "API Key 无法更改身份、密码或创建者账号")
		return
	}
	passwordHash := ""
	if input.Password != nil {
		hash, err := panelauth.HashPassword(*input.Password)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		passwordHash = hash
	}
	if input.Disabled != nil && *input.Disabled && s.sessionUserID(request) == request.PathValue("id") {
		writeError(w, http.StatusConflict, "cannot disable the current user session")
		return
	}
	user, err := s.store.UpdateUser(request.Context(), request.PathValue("id"), input, passwordHash)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "user.updated", user.ID, user.Username)
	s.revokeUserSessionsThrough(user.ID, user.AuthRevision-1)
	s.refreshUserAgentTrafficPolicies(request, user.ID)
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) deleteUser(w http.ResponseWriter, request *http.Request) {
	if s.store == nil {
		writeInternalError(w, errors.New("user store is unavailable"))
		return
	}
	if s.sessionUserID(request) == request.PathValue("id") {
		writeError(w, http.StatusConflict, "cannot disable the current user session")
		return
	}
	user, err := s.store.SetUserDisabled(request.Context(), request.PathValue("id"), true)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "user.disabled", user.ID, user.Username)
	s.revokeUserSessionsThrough(user.ID, user.AuthRevision)
	s.refreshUserAgentTrafficPolicies(request, user.ID)
	w.WriteHeader(http.StatusNoContent)
}

// purgeUser permanently removes an account. Nodes and configurations move to
// the administrator scope, grants are revoked and personal data is deleted;
// the response is 204 so the UI can simply refresh the account list.
func (s *Server) purgeUser(w http.ResponseWriter, request *http.Request) {
	if s.store == nil {
		writeInternalError(w, errors.New("user store is unavailable"))
		return
	}
	if s.sessionUserID(request) == request.PathValue("id") {
		writeError(w, http.StatusConflict, "cannot delete the current user session")
		return
	}
	user, err := s.store.PurgeUser(request.Context(), request.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.recordAudit(request, "user.purged", user.ID, user.Username+" deleted; fleet transferred, installation credentials and outstanding tasks revoked")
	s.revokeUserSessionsThrough(user.ID, user.AuthRevision)
	for _, agentID := range user.AgentIDs {
		s.refreshAgentTrafficPolicies(agentID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func validateUserRequest(input *core.UserRequest) error {
	username, err := panelauth.NormalizeUsername(input.Username)
	if err != nil {
		return err
	}
	input.Username = username
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	if utf8.RuneCountInString(input.DisplayName) > 100 {
		return &userInputError{"display name must be at most 100 characters"}
	}
	if !input.Role.Valid() {
		return &userInputError{"invalid user role"}
	}
	return panelauth.ValidatePassword(input.Password)
}

type userInputError struct{ message string }

func (e *userInputError) Error() string { return e.message }
