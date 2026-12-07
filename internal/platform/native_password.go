package platform

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const passwordPrefix = "$pbkdf2-sha256$600000$"

func validNewAccountPassword(v string) bool {
	n := utf8.RuneCountInString(v)
	return utf8.ValidString(v) && n >= 15 && n <= 128 && strings.TrimSpace(v) != ""
}

func hashAccountPassword(password string) (string, error) {
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt[:], 600000, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return passwordPrefix + enc.EncodeToString(salt[:]) + "$" + enc.EncodeToString(key), nil
}

func matchesAccountPassword(hash, password string) bool {
	if !strings.HasPrefix(hash, passwordPrefix) {
		return len(password) <= 72 && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
	}
	s, k, ok := strings.Cut(strings.TrimPrefix(hash, passwordPrefix), "$")
	if !ok || len(password) > 512 {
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

func (s *Server) revokeSessions(w http.ResponseWriter, r *http.Request) {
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
	s.cookie(w, "", -1)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var in struct{ Current, New string }
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !validNewAccountPassword(in.New) || in.Current == in.New {
		fail(w, 422, "新密码应与旧密码不同，长度为 15 至 128 个字符")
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
	_, err = tx.ExecContext(ctx, "UPDATE users SET password_hash=$2 WHERE id=$1", actor.ID, next)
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
	s.cookie(w, "", -1)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
