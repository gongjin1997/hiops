package httpx

import (
	"log"
	"net/http"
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
	WriteJSON(w, status, ErrorEnvelope{
		Error: ErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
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

// InternalError logs an unexpected error and replies with a generic 500 JSON error envelope.
func InternalError(w http.ResponseWriter, err error) {
	log.Printf("request failed: %v", err)
	FailCode(w, http.StatusInternalServerError, ErrCodeInternal, "操作未完成，请稍后重试", nil)
}
