package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"hash/fnv"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	IdempotencyKeyHeader      = "Idempotency-Key"
	IdempotencyReplayedHeader = "Idempotency-Replayed"
	DefaultIdempotencyTTL     = 24 * time.Hour
	maxIdempotencyKeyLen      = 128
	maxIdempotencyBodyBytes   = 2 << 20
)

// IdempotencySchema creates the control-plane idempotency key store (Migration v145, P5-01).
const IdempotencySchema = `
CREATE TABLE IF NOT EXISTS api_idempotency_keys (
 scope_key text NOT NULL,
 idem_key text NOT NULL,
 actor_id text NOT NULL DEFAULT '',
 method text NOT NULL,
 path text NOT NULL,
 request_sha256 text NOT NULL,
 status_code integer NOT NULL,
 content_type text NOT NULL DEFAULT 'application/json; charset=utf-8',
 response_body bytea NOT NULL DEFAULT ''::bytea,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 PRIMARY KEY (scope_key, idem_key)
);
CREATE INDEX IF NOT EXISTS api_idempotency_keys_expires_idx ON api_idempotency_keys(expires_at);
`

func validIdempotencyKey(key string) bool {
	if len(key) == 0 || len(key) > maxIdempotencyKeyLen {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

func idempotencyLockKey(scopeKey, idemKey string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("hiops:idem:"))
	_, _ = h.Write([]byte(scopeKey))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(idemKey))
	return int64(h.Sum64())
}

type responseRecorder struct {
	header      http.Header
	body        bytes.Buffer
	status      int
	wroteHeader bool
}

func newResponseRecorder() *responseRecorder {
	return &responseRecorder{header: make(http.Header)}
}

func (rr *responseRecorder) Header() http.Header { return rr.header }

func (rr *responseRecorder) WriteHeader(code int) {
	if !rr.wroteHeader {
		rr.status = code
		rr.wroteHeader = true
	}
}

func (rr *responseRecorder) Write(p []byte) (int, error) {
	if !rr.wroteHeader {
		rr.WriteHeader(http.StatusOK)
	}
	return rr.body.Write(p)
}

func (rr *responseRecorder) statusCode() int {
	if !rr.wroteHeader {
		return http.StatusOK
	}
	return rr.status
}

// IdempotencyMiddleware provides PostgreSQL-backed idempotent replay and conflict detection
// per 方案 3.4:
// - same Idempotency-Key + same request method/path/body -> replays cached response (without re-executing handler)
// - same Idempotency-Key + different request method/path/body -> returns 409 IDEMPOTENCY_CONFLICT
// - 5xx responses are NOT cached so transient server errors can be retried with the same key.
func IdempotencyMiddleware(db *sql.DB, ttl time.Duration, requireKey bool, actorScope func(*http.Request) string, next http.HandlerFunc) http.HandlerFunc {
	return idempotency(db, ttl, requireKey, actorScope, next, nil)
}

// AtomicIdempotency requires a key and commits the handler's mutation, audit and
// replay result together. Only successful responses commit. The authenticated
// caller supplies the scope and the handler must not commit or roll back tx.
func AtomicIdempotency(db *sql.DB, actorScope func(*http.Request) string, write func(http.ResponseWriter, *http.Request, *sql.Tx)) http.HandlerFunc {
	return idempotency(db, DefaultIdempotencyTTL, true, actorScope, nil, write)
}

func idempotency(db *sql.DB, ttl time.Duration, requireKey bool, actorScope func(*http.Request) string, next http.HandlerFunc, write func(http.ResponseWriter, *http.Request, *sql.Tx)) http.HandlerFunc {
	if ttl <= 0 {
		ttl = DefaultIdempotencyTTL
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if db == nil || (r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch && r.Method != http.MethodDelete) {
			if write != nil {
				Fail(w, http.StatusServiceUnavailable, "写入服务暂不可用")
				return
			}
			next(w, r)
			return
		}
		idemKey := strings.TrimSpace(r.Header.Get(IdempotencyKeyHeader))
		if idemKey == "" {
			if requireKey {
				FailCode(w, http.StatusBadRequest, ErrCodeIdempotencyRequired, "该执行类操作必须携带 Idempotency-Key 请求头", map[string]any{"header": IdempotencyKeyHeader})
				return
			}
			next(w, r)
			return
		}
		if !validIdempotencyKey(idemKey) {
			FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "Idempotency-Key 格式无效（长度 1-128 且仅允许可见 ASCII 字符）", map[string]any{"header": IdempotencyKeyHeader})
			return
		}

		// Buffer bounded request body so we can hash it and replay it to the downstream handler.
		var bodyBytes []byte
		if r.Body != nil {
			var err error
			bodyBytes, err = io.ReadAll(io.LimitReader(r.Body, maxIdempotencyBodyBytes+1))
			if err != nil {
				Fail(w, http.StatusBadRequest, "无法读取请求体")
				return
			}
			if len(bodyBytes) > maxIdempotencyBodyBytes {
				FailCode(w, http.StatusRequestEntityTooLarge, ErrCodePayloadTooLarge, "请求体超出幂等缓冲上限", nil)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}
		sum := sha256.Sum256(bodyBytes)
		reqHash := hex.EncodeToString(sum[:])

		actorID := ""
		if actorScope != nil {
			actorID = strings.TrimSpace(actorScope(r))
		}
		scopeKey := actorID + ":" + r.Method + ":" + r.URL.Path

		if write != nil {
			if actorID == "" {
				Fail(w, http.StatusUnauthorized, "请先登录")
				return
			}
			digest := sha256.Sum256([]byte(idemKey))
			idemKey = hex.EncodeToString(digest[:])
			scopeKey = "atomic:" + scopeKey
			w.Header().Set("Cache-Control", "no-store")
		}
		ctx := r.Context()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			InternalError(w, err)
			return
		}
		defer tx.Rollback()

		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, idempotencyLockKey(scopeKey, idemKey)); err != nil {
			InternalError(w, err)
			return
		}
		var savedMethod, savedPath, savedHash, savedContentType string
		var savedStatus int
		var savedBody []byte
		var expiresAt time.Time
		err = tx.QueryRowContext(ctx, `
SELECT method, path, request_sha256, status_code, content_type, response_body, expires_at
FROM api_idempotency_keys
WHERE scope_key=$1 AND idem_key=$2`, scopeKey, idemKey).
			Scan(&savedMethod, &savedPath, &savedHash, &savedStatus, &savedContentType, &savedBody, &expiresAt)
		if err == nil {
			if time.Now().UTC().Before(expiresAt) {
				_ = tx.Rollback()
				if savedMethod != r.Method || savedPath != r.URL.Path || savedHash != reqHash {
					var details map[string]any
					if write == nil {
						details = map[string]any{"idempotencyKey": idemKey}
					}
					FailCode(w, http.StatusConflict, ErrCodeIdempotencyConflict, "相同 Idempotency-Key 不能用于不同的请求内容", details)
					return
				}
				if savedContentType == "" {
					savedContentType = "application/json; charset=utf-8"
				}
				w.Header().Set("Content-Type", savedContentType)
				w.Header().Set(IdempotencyReplayedHeader, "true")
				w.WriteHeader(savedStatus)
				_, _ = w.Write(savedBody)
				return
			}
			if _, delErr := tx.ExecContext(ctx, `DELETE FROM api_idempotency_keys WHERE scope_key=$1 AND idem_key=$2`, scopeKey, idemKey); delErr != nil {
				InternalError(w, delErr)
				return
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			InternalError(w, err)
			return
		}

		// Execute handler under the held advisory transaction lock so concurrent identical
		// submissions serialize cleanly instead of double-executing.
		rec := newResponseRecorder()
		// A buffered error must use the ID already bound to the audit context.
		if id := requestID(w.Header()); id != "" {
			rec.Header().Set(RequestIDHeader, id)
		}
		if write != nil {
			write(rec, r, tx)
		} else {
			next(rec, r)
		}
		status := rec.statusCode()
		contentType := rec.Header().Get("Content-Type")
		if contentType == "" {
			contentType = "application/json; charset=utf-8"
		}
		respBytes := rec.body.Bytes()
		if status < http.StatusInternalServerError && (write == nil || status >= 200 && status < 300) {
			if _, insErr := tx.ExecContext(ctx, `
INSERT INTO api_idempotency_keys(scope_key, idem_key, actor_id, method, path, request_sha256, status_code, content_type, response_body, expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (scope_key, idem_key) DO NOTHING`,
				scopeKey, idemKey, actorID, r.Method, r.URL.Path, reqHash, status, contentType, respBytes, time.Now().UTC().Add(ttl)); insErr != nil {
				InternalError(w, insErr)
				return
			}
			if commErr := tx.Commit(); commErr != nil {
				InternalError(w, commErr)
				return
			}
		} else {
			_ = tx.Rollback()
		}

		for k, vals := range rec.Header() {
			if strings.EqualFold(k, RequestIDHeader) {
				SetRequestID(w.Header(), rec.Header())
				continue
			}
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(respBytes)
	}
}

// PurgeExpiredIdempotencyKeys deletes expired idempotency entries in batches of limit rows.
func PurgeExpiredIdempotencyKeys(ctx context.Context, db *sql.DB, limit int) (int64, error) {
	var total int64
	for {
		res, err := db.ExecContext(ctx, `
DELETE FROM api_idempotency_keys
WHERE ctid IN (
 SELECT ctid FROM api_idempotency_keys WHERE expires_at <= now() LIMIT $1
)`, limit)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		total += n
		if err != nil || n < int64(limit) {
			return total, err
		}
	}
}
