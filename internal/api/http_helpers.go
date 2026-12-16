package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func ptr[T any](value T) *T { return &value }

func bearerToken(request *http.Request) string {
	value := request.Header.Get("Authorization")
	prefix, token, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(prefix, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func agentID(request *http.Request) string {
	return strings.TrimSpace(request.Header.Get(authn.HeaderAgentID))
}

func validAgentID(value string) bool {
	if len(value) != 20 || !strings.HasPrefix(value, "agt_") {
		return false
	}
	for _, character := range value[4:] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func constantTokenMatch(token string, expected [32]byte) bool {
	if token == "" {
		return false
	}
	actual := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func decodeJSON(w http.ResponseWriter, request *http.Request, destination any, limit int64) error {
	request.Body = http.MaxBytesReader(w, request.Body, limit)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON value")
	}
	if _, key := requestAPIKey(request); key {
		raw, _ := json.Marshal(destination)
		if strings.Contains(string(raw), "[redacted") {
			switch destination.(type) {
			case *core.Config, *configEditInput, *configRetryInput:
			default:
				return errors.New("脱敏占位符不能作为新值保存；请省略未修改的敏感字段或明确替换")
			}
		}
	}
	return nil
}

func writeStoreError(w http.ResponseWriter, err error) {
	var portConflict *store.PortConflictError
	switch {
	case errors.Is(err, store.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.As(err, &portConflict):
		status := http.StatusConflict
		if errors.Is(err, store.ErrInvalid) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{
			"error":  chineseErrorMessage(status, err.Error()),
			"reason": portConflict.Reason,
			"code":   "port_conflict", "port": portConflict.Port, "field": portConflict.Field,
			"recovery_engine": portConflict.RecoveryEngine, "detail": core.RedactDiagnostic(err.Error()),
		})
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrSecretUnavailable):
		writeError(w, http.StatusServiceUnavailable, "protected credential storage is unavailable; configure QCH_CONFIG_ENCRYPTION_KEY")
	case errors.Is(err, store.ErrAuditUnavailable):
		writeError(w, http.StatusServiceUnavailable, "audit unavailable; enrollment credential was not disclosed")
	default:
		writeInternalError(w, err)
	}
}

func writeInternalError(w http.ResponseWriter, err error) {
	requestID, idErr := core.NewID("req")
	if idErr != nil {
		slog.Error("generate HTTP request ID", "error", idErr)
	}
	w.Header().Set("X-Request-ID", requestID)
	fields := []any{"request_id", requestID}
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		// PgError.Detail can contain the entire failing row, including secrets.
		fields = append(fields, "sqlstate", pgError.Code, "constraint", pgError.ConstraintName,
			"table", pgError.TableName, "schema", pgError.SchemaName,
			// Preserve store/operation wrappers (e.g. account lookup) while
			// excluding the database message, which can quote input values.
			"error", strings.ReplaceAll(err.Error(), pgError.Error(), "PostgreSQL error"))
	} else {
		fields = append(fields, "error", core.RedactDiagnostic(err.Error()))
	}
	body := map[string]string{"code": "internal_error", "error": chineseErrorMessage(http.StatusInternalServerError, "internal server error"), "request_id": requestID, "detail": safeInternalDiagnostic(err)}
	var schemaError *store.TaskSchemaError
	if errors.As(err, &schemaError) {
		fields = append(fields, "stage", "task_creation", "agent_id", schemaError.AgentID, "action", schemaError.Action)
		body["code"] = "task_schema_incompatible"
		body["stage"] = "task_creation"
		body["error"] = "任务创建失败，尚未进入 Agent 执行。请联系管理员检查控制面升级及数据库迁移状态。"
	}
	if failure, ok := w.(*failureResponseWriter); ok && readOnlyMethod(failure.request.Method) {
		stage := body["stage"]
		if stage == "" {
			stage = "data_read"
		}
		fields = append(fields, "method", failure.request.Method, "route", failure.request.Pattern,
			"resource", failure.request.URL.EscapedPath(), "stage", stage, "status", http.StatusInternalServerError)
	}
	slog.Error("HTTP request failed", fields...)
	writeJSON(w, http.StatusInternalServerError, body)
}

func writeRateLimitError(w http.ResponseWriter, delay time.Duration, message string) {
	seconds := (delay-1)/time.Second + 1
	w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
	writeError(w, http.StatusTooManyRequests, message)
}

func writeError(w http.ResponseWriter, status int, message string) {
	body := map[string]string{"error": chineseErrorMessage(status, core.RedactDiagnostic(message)), "detail": core.RedactDiagnostic(message)}
	switch status {
	case http.StatusBadRequest:
		body["code"] = "invalid_input"
	case http.StatusUnauthorized:
		body["code"] = "authentication_failed"
	case http.StatusForbidden:
		body["code"] = "permission_denied"
	case http.StatusNotFound:
		body["code"] = "not_found"
	case http.StatusConflict:
		body["code"] = "conflict"
	case http.StatusUnprocessableEntity:
		body["code"] = "unprocessable_entity"
	case http.StatusBadGateway:
		body["code"] = "bad_gateway"
	case http.StatusGatewayTimeout:
		body["code"] = "gateway_timeout"
	case http.StatusTooManyRequests:
		body["code"] = "rate_limited"
	case http.StatusServiceUnavailable:
		body["code"] = "service_unavailable"
	}
	id, err := core.NewID("req")
	if err == nil {
		w.Header().Set("X-Request-ID", id)
		body["request_id"] = id
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	if failure, ok := w.(*failureResponseWriter); ok {
		value = failure.failure(status, value)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("encode HTTP response", "error", err)
	}
}

// PgError can contain an entire failed row in Detail, and values in Message.
// Keep the causal wrappers and stable database identifiers, never row data.
func safeInternalDiagnostic(err error) string {
	return store.SafeFailureDiagnostic(err)
}
