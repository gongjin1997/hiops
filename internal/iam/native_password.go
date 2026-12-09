package iam

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

const (
	argon2Prefix        = "$argon2id$v=19$"
	argon2MemoryKiB     = 19456 // 19 MiB (OWASP recommended minimum for Argon2id)
	argon2Iterations    = 2
	argon2Parallelism   = 1
	argon2SaltLen       = 16
	argon2KeyLen        = 32
	legacyPBKDF2Prefix  = "$pbkdf2-sha256$600000$"
)

func validNewAccountPassword(v string) bool {
	return ValidPasswordPolicy(v)
}

func hashAccountPassword(password string) (string, error) {
	var salt [argon2SaltLen]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt[:], argon2Iterations, argon2MemoryKiB, argon2Parallelism, argon2KeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%sm=%d,t=%d,p=%d$%s$%s",
		argon2Prefix, argon2MemoryKiB, argon2Iterations, argon2Parallelism,
		enc.EncodeToString(salt[:]), enc.EncodeToString(key)), nil
}

func needsPasswordRehash(hash string) bool {
	return !strings.HasPrefix(hash, argon2Prefix)
}

func matchesAccountPassword(hash, password string) bool {
	if len(password) > 512 {
		return false
	}
	if strings.HasPrefix(hash, argon2Prefix) {
		return matchesArgon2id(hash, password)
	}
	if strings.HasPrefix(hash, legacyPBKDF2Prefix) {
		s, k, ok := strings.Cut(strings.TrimPrefix(hash, legacyPBKDF2Prefix), "$")
		if !ok {
			return false
		}
		salt, e := base64.RawStdEncoding.DecodeString(s)
		if e != nil || len(salt) != 16 {
			return false
		}
		stored, e := base64.RawStdEncoding.DecodeString(k)
		if e != nil || len(stored) != 32 {
			return false
		}
		computed, e := pbkdf2.Key(sha256.New, password, salt, 600000, 32)
		return e == nil && subtle.ConstantTimeCompare(stored, computed) == 1
	}
	return len(password) <= 72 && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func matchesArgon2id(hash, password string) bool {
	rest := strings.TrimPrefix(hash, argon2Prefix)
	parts := strings.Split(rest, "$")
	if len(parts) != 3 {
		return false
	}
	var mem uint32
	var iter uint32
	var threads uint8
	for _, kv := range strings.Split(parts[0], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false
		}
		switch k {
		case "m":
			mem = uint32(n)
		case "t":
			iter = uint32(n)
		case "p":
			if n == 0 || n > 255 {
				return false
			}
			threads = uint8(n)
		}
	}
	if mem == 0 || iter == 0 || threads == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil || len(salt) < 8 {
		return false
	}
	stored, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(stored) < 16 {
		return false
	}
	computed := argon2.IDKey([]byte(password), salt, iter, mem, threads, uint32(len(stored)))
	return subtle.ConstantTimeCompare(stored, computed) == 1
}

func (s *Service) revokeSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, _, err = lockLocalSession(r, tx, actor.ID, true); err != nil {
		changeHTTP(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=$1", actor.ID)
	if err == nil {
		err = accountEvent(ctx, tx, actor.ID, actor.ID, "session.revoke_all")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	s.clearSessionCookies(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Service) changePassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var in struct{ Current, New string }
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !validNewAccountPassword(in.New) || in.Current == in.New {
		fail(w, 422, "新密码须至少 12 位、包含至少三类字符，且不能与当前密码相同")
		return
	}
	if !s.allowPasswordAttempt(r) {
		fail(w, 429, "请求过多，请稍后再试")
		return
	}
	ctx := r.Context()
	var previous string
	err := s.DB.QueryRowContext(ctx, "SELECT u.password_hash FROM users u WHERE u.id=$1 AND "+activeLocalAccount, actor.ID).Scan(&previous)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 401, "会话已结束，请重新登录")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if !matchesAccountPassword(previous, in.Current) {
		fail(w, 403, "当前密码不匹配")
		return
	}
	next, err := hashAccountPassword(in.New)
	if err != nil {
		internalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	current, _, err := lockLocalSession(r, tx, actor.ID, true)
	if err != nil {
		changeHTTP(w, err)
		return
	}
	if current != previous {
		fail(w, 401, "账号凭据已变更，请重新登录")
		return
	}
	if err = checkPasswordHistoryTx(ctx, tx, actor.ID, previous, in.New); err != nil {
		changeHTTP(w, err)
		return
	}
	if err = recordPasswordHistoryTx(ctx, tx, actor.ID, previous); err != nil {
		internalError(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, "UPDATE users SET password_hash=$2, password_updated_at=clock_timestamp(), must_change_password=false WHERE id=$1", actor.ID, next)
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=$1", actor.ID)
	}
	if err == nil {
		err = accountEvent(ctx, tx, actor.ID, actor.ID, "credential.change")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	s.clearSessionCookies(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
