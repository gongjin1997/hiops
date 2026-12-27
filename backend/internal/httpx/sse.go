package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// SSEWriter streams Server-Sent Events (text/event-stream) with typed event IDs
// and Last-Event-ID resume support per 方案 3.4 & P5-01.
type SSEWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

// NewSSEWriter initializes SSE response headers and returns a flushing SSEWriter.
func NewSSEWriter(w http.ResponseWriter) (*SSEWriter, error) {
	var flusher http.Flusher
	for cur := w; cur != nil; {
		if f, ok := cur.(http.Flusher); ok {
			flusher = f
			break
		}
		if uw, ok := cur.(interface{ Unwrap() http.ResponseWriter }); ok {
			cur = uw.Unwrap()
			continue
		}
		break
	}
	if flusher == nil {
		return nil, errors.New("当前连接不支持事件流推送")
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	return &SSEWriter{w: w, flusher: flusher}, nil
}

// LastEventID returns the Last-Event-ID header (falling back to ?lastEventId= query param).
func LastEventID(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("Last-Event-ID")); v != "" {
		return v
	}
	return strings.TrimSpace(r.URL.Query().Get("lastEventId"))
}

// LastEventSeq parses LastEventID(r) as a non-negative integer sequence cursor (0 if empty).
func LastEventSeq(r *http.Request) (int64, error) {
	raw := LastEventID(r)
	if raw == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, errors.New("Last-Event-ID 参数无效")
	}
	return seq, nil
}

// SendEvent writes one SSE frame with optional id and event name, JSON-encoding data
// unless data is already a string or []byte, and immediately flushes.
func (s *SSEWriter) SendEvent(id, event string, data any) error {
	var payload string
	switch v := data.(type) {
	case string:
		payload = v
	case []byte:
		payload = string(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		payload = string(raw)
	}
	var b strings.Builder
	if id != "" {
		id = strings.ReplaceAll(strings.ReplaceAll(id, "\r", ""), "\n", "")
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteByte('\n')
	}
	if event != "" {
		event = strings.ReplaceAll(strings.ReplaceAll(event, "\r", ""), "\n", "")
		b.WriteString("event: ")
		b.WriteString(event)
		b.WriteByte('\n')
	}
	for _, line := range strings.Split(payload, "\n") {
		b.WriteString("data: ")
		b.WriteString(strings.TrimSuffix(line, "\r"))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	if _, err := fmt.Fprint(s.w, b.String()); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// Heartbeat writes an SSE keepalive comment frame and flushes.
func (s *SSEWriter) Heartbeat() error {
	if _, err := fmt.Fprint(s.w, ": heartbeat\n\n"); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}
