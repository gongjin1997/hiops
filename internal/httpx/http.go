package httpx

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"

	"github.com/lib/pq"
)

const (
	APIV1Prefix       = "/api/v1"
	SessionCookieName = "hiops_session"
	CSRFCookieName    = "hiops_csrf"
)

// Actor represents an authenticated platform principal and optional environment role.
type Actor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Username    string `json:"username"`
	Role        string `json:"role,omitempty"`
	IsAdmin     bool   `json:"isAdmin"`
	SubjectType string `json:"subjectType,omitempty"`
}

// ReleaseError is a domain HTTP error carrying status code, optional machine code,
// user-facing Chinese message, and optional structured details.
type ReleaseError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *ReleaseError) Error() string { return e.Message }

// WriteJSON writes a UTF-8 JSON response body with the given HTTP status.
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}

// Decode decodes a bounded (2 MiB) strict JSON request body.
func Decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	return DecodeLimit(w, r, dst, 2<<20)
}

// DecodeLimit decodes a strict JSON request body rejecting unknown fields and trailing data.
func DecodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		Fail(w, http.StatusBadRequest, "请求内容无效")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		Fail(w, http.StatusBadRequest, "请求包含额外内容")
		return false
	}
	return true
}

// ReadLimit parses a bounded ?limit= query parameter.
func ReadLimit(w http.ResponseWriter, r *http.Request, fallback, limitMax int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > limitMax {
		Fail(w, http.StatusBadRequest, "分页大小无效")
		return 0, false
	}
	return n, true
}

// handleAPI mounts a canonical /api/v1 route and an optional compatibility prefix alias.
// Unexported so every /api/v1 route must register via RegisterAPI or RegisterEnvAPI with
// a declared RouteSpec (P5-01, 2026-12-09 审计建议 3).
func handleAPI(m *http.ServeMux, legacyPrefix, method, suffix string, h http.HandlerFunc) {
	m.HandleFunc(method+" "+APIV1Prefix+suffix, h)
	if legacyPrefix != "" {
		m.HandleFunc(method+" "+legacyPrefix+suffix, h)
	}
}

// HandleAgentRoute registers a canonical /agent/v1 route and an optional legacy agent prefix alias.
func HandleAgentRoute(m *http.ServeMux, legacyAgentPrefix, method, agentPath string, h http.HandlerFunc) {
	m.HandleFunc(method+" "+agentPath, h)
	if legacyAgentPrefix != "" {
		if suffix, ok := strings.CutPrefix(agentPath, agentproto.APIPrefix); ok {
			m.HandleFunc(method+" "+legacyAgentPrefix+suffix, h)
		}
	}
}

type observationKey struct{}

// ScopeObservation records the environment ID resolved by a handler for telemetry attribution.
type ScopeObservation struct {
	Project string
}

// WithProjectObserver attaches a ScopeObservation pointer to ctx for telemetry instrumentation.
func WithProjectObserver(ctx context.Context, observer *ScopeObservation) context.Context {
	return context.WithValue(ctx, observationKey{}, observer)
}

// ObserveProject records the active environment ID on the request's telemetry observer if present.
func ObserveProject(r *http.Request, project string) {
	if scope, ok := r.Context().Value(observationKey{}).(*ScopeObservation); ok {
		scope.Project = project
	}
}

// ReleaseConflict constructs a 409 ReleaseError.
func ReleaseConflict(message string) error {
	return &ReleaseError{Status: http.StatusConflict, Message: message}
}

// ChangeBad constructs a 400 ReleaseError.
func ChangeBad(message string) error {
	return &ReleaseError{Status: http.StatusBadRequest, Message: message}
}

// ValidLabel checks a standard 1..150 non-blank name label.
func ValidLabel(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 150 }

// RequireEnvironment verifies that env is registered as a target environment under project p.
func RequireEnvironment(ctx context.Context, tx *sql.Tx, p, env string) (bool, error) {
	var protected bool
	err := tx.QueryRowContext(ctx, "SELECT protected FROM env_targets WHERE project_id=$1 AND slug=$2", p, env).Scan(&protected)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ChangeBad("请先在本环境登记目标环境")
	}
	return protected, err
}

// BindApplication ensures an application slug exists under project p and is not archived.
func BindApplication(ctx context.Context, tx *sql.Tx, p, app string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO env_apps(project_id,slug,name) VALUES($1,$2,$2) ON CONFLICT DO NOTHING", p, app)
	if err != nil {
		return err
	}
	var archived bool
	err = tx.QueryRowContext(ctx, "SELECT archived FROM env_apps WHERE project_id=$1 AND slug=$2 FOR SHARE", p, app).Scan(&archived)
	if err == nil && archived {
		return ReleaseConflict("该应用已归档")
	}
	return err
}

// ChangeReason validates an audit/change rationale string.
func ChangeReason(s string) bool {
	// F-13: a reason is optional everywhere. When given it is kept, so it only
	// has to fit the column and carry no NUL byte.
	return len(s) <= 2400 && strings.IndexByte(s, 0) < 0
}

// RespondReleaseError writes a standardized HTTP error for ReleaseError, sql.ErrNoRows, or production change gate errors.
func RespondReleaseError(w http.ResponseWriter, err error) {
	var gate *pq.Error
	if errors.As(err, &gate) && (gate.Constraint == "hiops_production_change" || gate.Constraint == "relay_production_change") {
		Fail(w, http.StatusConflict, "生产环境需要先申请变更并由其他管理员批准")
		return
	}
	var decision *ReleaseError
	switch {
	case errors.As(err, &decision):
		FailCode(w, decision.Status, decision.Code, decision.Message, decision.Details)
	case errors.Is(err, sql.ErrNoRows):
		Fail(w, http.StatusNotFound, "记录不存在")
	default:
		InternalError(w, err)
	}
}

// ChangeHTTP translates domain/database errors into HTTP JSON errors.
func ChangeHTTP(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var re *ReleaseError
	if errors.As(err, &re) {
		RespondReleaseError(w, err)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		Fail(w, http.StatusNotFound, "记录不存在或超出环境范围")
		return
	}
	InternalError(w, err)
}

// InventoryError maps PostgreSQL unique/FK/check errors to 409/422 before falling back to ChangeHTTP.
func InventoryError(w http.ResponseWriter, err error) {
	var p *pq.Error
	if errors.As(err, &p) {
		switch p.Code {
		case "23505":
			Fail(w, http.StatusConflict, "名称、资产标识或独占分配发生冲突")
			return
		case "23503", "23514":
			Fail(w, http.StatusUnprocessableEntity, "引用的对象、拓扑树或输入无效")
			return
		}
	}
	ChangeHTTP(w, err)
}

// PortalInput is an alias for dynamic JSON payloads used by portal routes.
type PortalInput = map[string]any

// PortalText returns a string rendering of in[key], or "" if nil/missing.
func PortalText(in PortalInput, key string) string {
	if val := in[key]; val != nil {
		return fmt.Sprint(val)
	}
	return ""
}

// ReadPortalInput decodes a JSON object from r.Body with json.Number preservation.
func ReadPortalInput(w http.ResponseWriter, r *http.Request) (PortalInput, bool) {
	in := PortalInput{}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.UseNumber()
	if err := d.Decode(&in); err != nil || in == nil {
		Fail(w, http.StatusBadRequest, "请求体格式错误")
		return nil, false
	}
	return in, true
}

// PortalPaging extracts pageNum and pageSize query parameters.
func PortalPaging(r *http.Request) (int64, int64, error) {
	number, size := int64(1), int64(10)
	for k, item := range map[string]*int64{"pageSize": &size, "pageNum": &number} {
		if raw := r.URL.Query().Get(k); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || v < 1 {
				return 0, 0, &ReleaseError{Status: http.StatusBadRequest, Message: "分页参数错误"}
			}
			*item = v
		}
	}
	return number, size, nil
}

// PortalBusinessResponse writes a portal status-envelope JSON response.
func PortalBusinessResponse(w http.ResponseWriter, out any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err == nil {
		WriteJSON(w, http.StatusOK, out)
		return
	}
	var app *ReleaseError
	if errors.As(err, &app) {
		WriteJSON(w, http.StatusOK, PortalInput{"status": "1001", "message": app.Error()})
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		WriteJSON(w, http.StatusOK, PortalInput{"status": "1001", "message": "记录不存在"})
		return
	}
	InternalError(w, err)
}

// LongTransferTimeout is how long one file upload or download may take. The server's
// default read and write deadlines are 2 minutes, which cut a 128 MB file off on links
// slower than about 1 MB/s.
const LongTransferTimeout = 30 * time.Minute

// AllowLongTransfer extends this request's read and write deadlines to LongTransferTimeout.
// Call it at the start of a handler that receives or sends a file.
func AllowLongTransfer(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(LongTransferTimeout)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}
