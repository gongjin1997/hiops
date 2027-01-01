package httpx

import (
	"hiops/internal/iam/perm"
	"hiops/internal/store"

	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	APIV1Prefix       = "/api/v1"
	SessionCookieName = "hiops_session"
	CSRFCookieName    = "hiops_csrf"
)

// AuthorizeChange 在写入事务中重查环境和操作权限。
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id string, requested perm.Level) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &ReleaseError{Status: http.StatusForbidden, Message: "无权执行当前变更操作"})
}

func AgentHeader(r *http.Request) (string, string) {
	id := r.Header.Get("X-Node-ID")
	auth := strings.Fields(r.Header.Get("Authorization"))
	if !ValidText(id, 128) || len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") || len(auth[1]) > 1024 {
		return "", ""
	}
	return id, store.TokenDigest(auth[1])
}

// ProjectAuth checks the minimum level in the requested environment.
type ProjectAuth func(http.ResponseWriter, *http.Request, perm.Level) (Actor, bool)

// Actor represents an authenticated platform principal.
type Actor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Username    string `json:"username"`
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

// ErrTrailingJSON reports content after the one JSON value a strict decode reads.
var ErrTrailingJSON = errors.New("请求包含额外内容")

// StrictJSON decodes exactly one JSON value from src into dst, rejecting
// unknown fields and anything after the value. Every strict request or file
// decoder uses it, so the rules stay the same everywhere.
func StrictJSON(src io.Reader, dst any) error {
	decoder := json.NewDecoder(src)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return ErrTrailingJSON
	}
	return nil
}

// DecodeLimit decodes a strict JSON request body rejecting unknown fields and trailing data.
func DecodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := StrictJSON(r.Body, dst); err != nil {
		if errors.Is(err, ErrTrailingJSON) {
			Fail(w, http.StatusBadRequest, "请求包含额外内容")
		} else {
			Fail(w, http.StatusBadRequest, "请求内容无效")
		}
		return false
	}
	return true
}

// HandleAgentRoute registers the current node protocol path only.
func HandleAgentRoute(m *http.ServeMux, method, agentPath string, h http.HandlerFunc) {
	m.HandleFunc(method+" "+agentPath, h)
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

// Reject 是业务上的拒绝：message 给人看，status 是响应的状态码。
func Reject(status int, message string) error {
	return &ReleaseError{Status: status, Message: message}
}

// ReleaseConflict constructs a 409 ReleaseError.
func ReleaseConflict(message string) error {
	return &ReleaseError{Status: http.StatusConflict, Message: message}
}

// ValidLabel checks a standard 1..150 non-blank name label.
func ValidLabel(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 150 }

// ChangeReason validates an audit/change rationale string.
func ChangeReason(s string) bool {
	// F-13: a reason is optional everywhere. When given it is kept, so it only
	// has to fit the column and carry no NUL byte.
	return len(s) <= 2400 && strings.IndexByte(s, 0) < 0
}

// RespondReleaseError 将发布与编排的业务错误写入响应。
func RespondReleaseError(w http.ResponseWriter, err error) {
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

// StoreError maps PostgreSQL unique/FK/check errors to 409/422 before falling back to ChangeHTTP.
// The log names the constraint, never the row.
func StoreError(w http.ResponseWriter, err error) {
	var p *pq.Error
	if errors.As(err, &p) {
		switch p.Code {
		case "23505", "23503", "23514":
			log.Printf("request refused id=%s: sqlstate=%s constraint=%s", SetRequestID(w.Header(), w.Header()), p.Code, p.Constraint)
		}
		switch p.Code {
		case "23505":
			Fail(w, http.StatusConflict, "和已有的记录冲突，名称或标识可能重复")
			return
		case "23503", "23514":
			Fail(w, http.StatusUnprocessableEntity, "输入无效：引用的对象不存在，或内容不符合要求")
			return
		}
	}
	ChangeHTTP(w, err)
}

// PortalInput is an alias for dynamic JSON payloads used by portal routes.
type PortalInput = map[string]any

// LongTransferTimeout is an idle deadline. Large transfers refresh it after
// each read or write; normal API handlers retain the server's short deadlines.
const LongTransferTimeout = 30 * time.Minute

// AllowLongTransfer extends this request's read and write deadlines to LongTransferTimeout.
// Call it at the start of a handler that receives or sends a file.
func AllowLongTransfer(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(LongTransferTimeout)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}

// StreamBody keeps single-request command-line imports alive while bytes flow.
func StreamBody(w http.ResponseWriter, r *http.Request) {
	r.Body = &idleBody{r.Body, http.NewResponseController(w)}
}

type idleBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (r *idleBody) Read(b []byte) (int, error) {
	deadline := time.Now().Add(LongTransferTimeout)
	_ = r.rc.SetReadDeadline(deadline)
	_ = r.rc.SetWriteDeadline(deadline)
	return r.ReadCloser.Read(b)
}

// ServeTransfer implements byte ranges for immutable files and keeps slow
// but active readers alive. The digest also serves as the strong validator.
func ServeTransfer(w http.ResponseWriter, req *http.Request, filename, digest string, src io.ReadSeeker) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("ETag", `"`+digest+`"`)
	if filename != "" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	}
	if strings.Contains(req.Header.Get("Range"), ",") {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	http.ServeContent(TransferResponse(w), req, filename, time.Time{}, src)
}

// TransferResponse allows a verified stream to prepare its first byte without
// a fixed whole-request timeout. Every network write has an idle deadline.
func TransferResponse(w http.ResponseWriter) http.ResponseWriter {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	return &transferResponse{w, rc}
}

type transferResponse struct {
	http.ResponseWriter
	controller *http.ResponseController
}

func (s *transferResponse) Unwrap() http.ResponseWriter { return s.ResponseWriter }
func (s *transferResponse) Write(p []byte) (int, error) {
	_ = s.controller.SetWriteDeadline(time.Now().Add(LongTransferTimeout))
	return s.ResponseWriter.Write(p)
}
