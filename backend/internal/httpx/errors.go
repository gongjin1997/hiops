package httpx

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"
)

// Canonical /api/v1 error codes (方案 3.4, P5-01).
const (
	ErrCodeBadRequest           = "BAD_REQUEST"
	ErrCodeUnauthorized         = "UNAUTHORIZED"
	ErrCodeForbidden            = "FORBIDDEN"
	ErrCodeNotFound             = "NOT_FOUND"
	ErrCodeMethodNotAllowed     = "METHOD_NOT_ALLOWED"
	ErrCodeConflict             = "CONFLICT"
	ErrCodeIdempotencyConflict  = "IDEMPOTENCY_CONFLICT"
	ErrCodeIdempotencyRequired  = "IDEMPOTENCY_KEY_REQUIRED"
	ErrCodePreconditionFailed   = "PRECONDITION_FAILED"
	ErrCodePayloadTooLarge      = "PAYLOAD_TOO_LARGE"
	ErrCodeValidationFailed     = "VALIDATION_FAILED"
	ErrCodeGateUnsatisfied      = "GATE_UNSATISFIED"
	ErrCodePreconditionRequired = "PRECONDITION_REQUIRED"
	ErrCodeRateLimited          = "RATE_LIMITED"
	ErrCodeInternal             = "INTERNAL_ERROR"
	ErrCodeBadGateway           = "BAD_GATEWAY"
	ErrCodeServiceUnavailable   = "SERVICE_UNAVAILABLE"
	ErrCodeStorageFull          = "STORAGE_FULL"
)

// ErrorBody is the structured error object required by 方案 3.4:
// {"error":{"code":"…","message":"…","details":{…}}}.
type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// ErrorEnvelope is the unified /api/v1 JSON error response envelope.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// GateViolation describes an unsatisfied backend workflow or delivery gate condition.
type GateViolation struct {
	Gate    string `json:"gate"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	Target  string `json:"target,omitempty"`
}

// FieldError describes one request field validation error (P5-24 G05).
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// FieldErrors collects multiple request field validation errors before replying with 422.
type FieldErrors struct {
	items []FieldError
}

// Add appends a field validation error if message is non-empty.
func (f *FieldErrors) Add(field, message string) {
	if f == nil {
		return
	}
	field = strings.TrimSpace(field)
	message = strings.TrimSpace(message)
	if message == "" {
		return
	}
	f.items = append(f.items, FieldError{Field: field, Message: message})
}

// Line 去掉首尾空白，检查一行文字：不能含控制字符，不能超过 limit 个字符。
func (f *FieldErrors) Line(field, label, value string, limit int) string {
	value = strings.TrimSpace(value)
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		f.Add(field, label+"不能包含换行等控制字符")
	} else if utf8.RuneCountInString(value) > limit {
		f.Add(field, fmt.Sprintf("%s不能超过 %d 个字符", label, limit))
	}
	return value
}

// Name 和 Line 一样，但必须填写。
func (f *FieldErrors) Name(field, label, value string, limit int) string {
	if value = f.Line(field, label, value, limit); value == "" {
		f.Add(field, "请填写"+label)
	}
	return value
}

// Note 去掉首尾空白，检查一段可以换行的说明。
func (f *FieldErrors) Note(field, label, value string, limit int) string {
	value = strings.TrimSpace(value)
	if strings.ContainsRune(value, 0) {
		f.Add(field, label+"不能包含空字符")
	} else if utf8.RuneCountInString(value) > limit {
		f.Add(field, fmt.Sprintf("%s不能超过 %d 个字符", label, limit))
	}
	return value
}

// OneField 是只有一个字段出错时的错误。
func OneField(field, message string) error {
	return &FieldErrors{items: []FieldError{{Field: field, Message: message}}}
}

// Any reports whether at least one field error has been recorded.
func (f *FieldErrors) Any() bool {
	return f != nil && len(f.items) > 0
}

// List returns a copy of all collected field errors.
func (f *FieldErrors) List() []FieldError {
	if f == nil || len(f.items) == 0 {
		return nil
	}
	out := make([]FieldError, len(f.items))
	copy(out, f.items)
	return out
}

// Err returns f as an error when non-empty, or nil otherwise.
func (f *FieldErrors) Err() error {
	if !f.Any() {
		return nil
	}
	return f
}

// Error summarizes collected field errors for logging and error interfaces.
func (f *FieldErrors) Error() string {
	if f == nil || len(f.items) == 0 {
		return ""
	}
	if len(f.items) == 1 {
		return f.items[0].Message
	}
	return fmt.Sprintf("%s（共 %d 项校验失败）", f.items[0].Message, len(f.items))
}

// ReleaseError 保留字段明细，供编排和定时任务在事务内汇总，或在入口返回 422。
func (f *FieldErrors) ReleaseError() error {
	if !f.Any() {
		return nil
	}
	return &ReleaseError{Status: http.StatusUnprocessableEntity, Code: ErrCodeValidationFailed, Message: f.Error(), Details: map[string]any{"fields": f.List()}}
}

func ReleaseField(field, message string) error {
	var f FieldErrors
	f.Add(field, message)
	return f.ReleaseError()
}

// CollectRelease 只合并字段校验失败，权限、冲突和存储错误交给调用方处理。
func (f *FieldErrors) CollectRelease(prefix string, err error) error {
	if err == nil {
		return nil
	}
	e, ok := errors.AsType[*ReleaseError](err)
	if !ok || e.Status != http.StatusUnprocessableEntity || e.Code != ErrCodeValidationFailed {
		return err
	}
	fields, _ := e.Details["fields"].([]FieldError)
	if len(fields) == 0 {
		return err
	}
	for _, item := range fields {
		f.Add(prefix+item.Field, item.Message)
	}
	return nil
}

// AsFieldErrors unwraps err into *FieldErrors when present.
func AsFieldErrors(err error) (*FieldErrors, bool) {
	var fe *FieldErrors
	if errors.As(err, &fe) && fe != nil && fe.Any() {
		return fe, true
	}
	return nil, false
}

// CommandResult is the canonical response payload for imperative state-transition commands.
type CommandResult struct {
	Action     string         `json:"action"`
	ResourceID string         `json:"resourceId"`
	Status     string         `json:"status"`
	Message    string         `json:"message,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
}

// DefaultErrorCode maps an HTTP status code to its canonical platform error code.
func DefaultErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return ErrCodeBadRequest
	case http.StatusUnauthorized:
		return ErrCodeUnauthorized
	case http.StatusForbidden:
		return ErrCodeForbidden
	case http.StatusNotFound:
		return ErrCodeNotFound
	case http.StatusMethodNotAllowed:
		return ErrCodeMethodNotAllowed
	case http.StatusConflict:
		return ErrCodeConflict
	case http.StatusPreconditionFailed:
		return ErrCodePreconditionFailed
	case http.StatusRequestEntityTooLarge:
		return ErrCodePayloadTooLarge
	case http.StatusUnprocessableEntity:
		return ErrCodeValidationFailed
	case http.StatusPreconditionRequired:
		return ErrCodePreconditionRequired
	case http.StatusTooManyRequests:
		return ErrCodeRateLimited
	case http.StatusBadGateway:
		return ErrCodeBadGateway
	case http.StatusServiceUnavailable:
		return ErrCodeServiceUnavailable
	case http.StatusInsufficientStorage:
		return ErrCodeStorageFull
	default:
		if status >= 400 && status < 500 {
			return ErrCodeBadRequest
		}
		return ErrCodeInternal
	}
}

// Fail writes the unified error envelope {"error":{"code":"…","message":"…"}}.
func Fail(w http.ResponseWriter, status int, message string) {
	FailCode(w, status, DefaultErrorCode(status), message, nil)
}

// FailCode writes the unified error envelope with an explicit machine code and optional details.
func FailCode(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if code == "" {
		code = DefaultErrorCode(status)
	}
	if status == http.StatusInternalServerError {
		// Never forward caller-provided diagnostics or request fields for a 500.
		writeInternalError(w, code, nil)
		return
	}
	WriteJSON(w, status, ErrorEnvelope{
		Error: ErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

// FailFields writes a 422 VALIDATION_FAILED response with structured details.fields (P5-24 G05).
func FailFields(w http.ResponseWriter, fields []FieldError) {
	clean := FieldErrors{items: make([]FieldError, 0, len(fields))}
	for _, row := range fields {
		clean.Add(row.Field, row.Message)
	}
	if !clean.Any() {
		FailCode(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, "请求参数校验未通过", nil)
		return
	}
	FailCode(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, clean.Error(), map[string]any{"fields": clean.items})
}

// FailField writes a 422 VALIDATION_FAILED response targeting a single field path.
func FailField(w http.ResponseWriter, field, message string) {
	FailFields(w, []FieldError{{Field: field, Message: message}})
}

// FailGate writes a structured backend gate rejection error with unsatisfied gate reasons.
func FailGate(w http.ResponseWriter, status int, message string, violations []GateViolation) {
	if status == 0 {
		status = http.StatusConflict
	}
	details := map[string]any{
		"violations": violations,
	}
	FailCode(w, status, ErrCodeGateUnsatisfied, message, details)
}

// RequestIDHeader is the correlation key shared with the audit middleware.
const RequestIDHeader = "X-Request-Id"

// ValidText 只接受有效且非空的 UTF-8 文本，按字节限长并排除控制字符。
func ValidText(text string, size int) bool {
	return utf8.ValidString(text) && len(text) > 0 && len(text) <= size && strings.IndexFunc(text, unicode.IsControl) == -1
}

// ValidSlug 校验应用、编排步骤和网关别名使用的短标识。
func ValidSlug(s string) bool { return len(s) <= 64 && slugPattern.MatchString(s) }

var slugPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var generatedRequestID = regexp.MustCompile(`^req_[0-9a-f]{24}$`)

// Reject ambiguous headers, control characters and recognizable credentials.
// Proxies may combine repeated values with commas. Never truncate such input.
func requestID(h http.Header) string {
	var id string
	for name, values := range h {
		if !strings.EqualFold(name, RequestIDHeader) {
			continue
		}
		if id != "" || len(values) != 1 || !requestIDPattern.MatchString(values[0]) {
			return ""
		}
		id = values[0]
	}
	lower := strings.ToLower(id)
	if strings.HasPrefix(lower, "hiops_pat_") ||
		(strings.HasPrefix(lower, "eyj") && strings.Contains(id, ".")) {
		return ""
	}
	return id
}

// SetRequestID selects one safe ID from src and replaces all variants of
// the response header. src may be dst when no middleware installed the ID.
func SetRequestID(dst, src http.Header) string {
	id := requestID(src)
	if id == "" {
		var b [12]byte
		rand.Read(b[:])
		id = "req_" + hex.EncodeToString(b[:])
	}
	for name := range dst {
		if name != RequestIDHeader && strings.EqualFold(name, RequestIDHeader) {
			delete(dst, name)
		}
	}
	dst.Set(RequestIDHeader, id)
	return id
}

// InternalError keeps the cause out of both the response and service log.
// Even formatting an error can expose database values or request contents.
func InternalError(w http.ResponseWriter, err error) {
	writeInternalError(w, ErrCodeInternal, err)
}

// WriteFailure 标记读取期间同步状态的写入错误。即使请求已经断开也要保留错误编号。
type WriteFailure struct{ Err error }

func (WriteFailure) Error() string   { return "同步状态写入失败" }
func (f WriteFailure) Unwrap() error { return f.Err }

// queryCanceled 只识别断开请求引起的查询中止。仍在等待、超时或其他数据库故障都要报错。
func queryCanceled(r *http.Request, err error) bool {
	if r.Context().Err() != context.Canceled {
		return false
	}
	if _, writing := errors.AsType[WriteFailure](err); writing {
		return false
	}
	var pg *pq.Error
	return errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrTxDone) ||
		errors.Is(err, driver.ErrBadConn) || errors.As(err, &pg) && pg.Code == "57014"
}

// AgentPollError 只用于节点轮询。已断开的节点不会再读取结果，真实故障和业务拒绝仍按原规则返回。
func AgentPollError(w http.ResponseWriter, r *http.Request, err error) {
	if !queryCanceled(r, err) {
		RespondReleaseError(w, err)
	}
}

// ReadOneError 显式处理详情缺失，其余失败按只读请求处理。
func ReadOneError(w http.ResponseWriter, r *http.Request, err error, missing string) {
	if errors.Is(err, sql.ErrNoRows) {
		Fail(w, http.StatusNotFound, missing)
		return
	}
	ReadError(w, r, err)
}

func ReadError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Method != http.MethodGet || !queryCanceled(r, err) {
		InternalError(w, err)
	}
}

func writeInternalError(w http.ResponseWriter, code string, err error) {
	id := SetRequestID(w.Header(), w.Header())
	if err == nil {
		log.Printf("request failed id=%s: internal error", id)
	} else {
		log.Printf("request failed id=%s: internal error (type=%T)", id, err)
	}
	short := id
	// The short display omits the fixed prefix of server-generated IDs.
	if generatedRequestID.MatchString(id) {
		short = id[4:]
	}
	short = short[:min(len(short), 8)]
	WriteJSON(w, http.StatusInternalServerError, ErrorEnvelope{Error: ErrorBody{
		Code:    code,
		Message: "操作未完成（编号 " + short + "），请稍后重试或把编号发给管理员",
		Details: map[string]any{"requestId": id},
	}})
}

// Rejection is an explicitly public business reason. Only construct it from
// application-controlled text. Never convert a storage or provider error.
type Rejection string

func (r Rejection) Error() string { return string(r) }

// PublicMessage preserves the safe reason but never exposes its diagnostic
// wrapper. Keep the request identifier and concrete error type for correlation,
// following the same logging rule as InternalError.
func PublicMessage(w http.ResponseWriter, err error, fallback string) string {
	var reason Rejection
	if errors.As(err, &reason) && strings.TrimSpace(string(reason)) != "" {
		return string(reason)
	}
	id := SetRequestID(w.Header(), w.Header())
	log.Printf("request rejected id=%s: cause type=%T", id, err)
	return fallback
}
