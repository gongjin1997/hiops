package httpx

import (
	"context"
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

// ReadEventQuery 在写出事件流响应头前校验续读位置和订阅选项。
// 浏览器自动重连会沿用原网址，Last-Event-ID 即使是 0 也优先于网址中的 after。
func ReadEventQuery(w http.ResponseWriter, r *http.Request, option string) (after int64, enabled, ok bool) {
	q, ok := ReadSingleQuery(w, r, "after", option)
	if !ok {
		return 0, false, false
	}
	on, off := "1", "0"
	if option == "follow" {
		on, off, enabled = "true", "false", true
	}
	if q.Has(option) {
		switch q.Get(option) {
		case on:
			enabled = true
		case off:
			enabled = false
		default:
			FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "事件订阅选项无效", map[string]any{"field": option})
			return 0, false, false
		}
	}
	ids := r.Header.Values("Last-Event-ID")
	if len(ids) == 0 {
		ids = q["after"]
	}
	if len(ids) == 0 {
		return 0, enabled, true
	}
	seq, err := strconv.ParseUint(ids[0], 10, 63)
	if len(ids) != 1 || err != nil {
		Fail(w, http.StatusBadRequest, "事件游标无效")
		return 0, false, false
	}
	return int64(seq), enabled, true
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

// EventPages streams an append-only log in bounded pages. Read returns
// events strictly after its cursor. Sequence numbers may have gaps.
type EventPages[T any] struct {
	Read       func(ctx context.Context, after int64) ([]T, error)
	Fields     func(*T) (seq int64, event string)
	SinglePage bool
}

// SendThrough sends only the events visible at the caller's status snapshot.
// Do not acknowledge an incomplete range or keep a transaction open while
// waiting for the client. The next poll handles any concurrent appends.
func (p EventPages[T]) SendThrough(ctx context.Context, s *SSEWriter, after, through int64) (int64, error) {
	for after < through {
		if err := ctx.Err(); err != nil {
			return after, err
		}
		page, err := p.Read(ctx, after)
		if err != nil {
			return after, err
		}
		if len(page) == 0 {
			return after, errors.New("事件流未读到预期的末条记录")
		}
		for i := range page {
			if err := ctx.Err(); err != nil {
				return after, err
			}
			seq, name := p.Fields(&page[i])
			if seq <= after || seq > through {
				return after, errors.New("事件流序号与读取范围不一致")
			}
			if err = s.SendEvent(strconv.FormatInt(seq, 10), name, &page[i]); err != nil {
				return after, err
			}
			after = seq
			if after == through {
				return after, nil
			}
		}
		if p.SinglePage {
			break
		}
	}
	return after, nil
}
