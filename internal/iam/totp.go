package iam

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	totpPeriodSeconds = 30
	totpDigits        = 6
	totpSkewSteps     = 1
	totpIssuer        = "Hand Infra OPS"
	recoveryCodeCount = 8
)

// GenerateTOTPSecret creates a cryptographically random 20-byte Base32-encoded TOTP secret (RFC 6238).
func GenerateTOTPSecret() (string, error) {
	var raw [20]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:]), nil
}

// ComputeTOTPAt computes the 6-digit RFC 6238 SHA-1 TOTP code for secretBase32 at timestamp t.
func ComputeTOTPAt(secretBase32 string, t time.Time) (string, error) {
	clean := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secretBase32), " ", ""))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(clean)
	if err != nil {
		key, err = base32.StdEncoding.DecodeString(clean)
		if err != nil {
			return "", fmt.Errorf("invalid base32 totp secret: %w", err)
		}
	}
	counter := uint64(t.Unix() / totpPeriodSeconds)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1000000), nil
}

// VerifyTOTPAt verifies a 6-digit TOTP code against secretBase32 within ±1 time step.
func VerifyTOTPAt(secretBase32, code string, now time.Time) bool {
	_, ok := verifyTOTPWithStep(secretBase32, code, now)
	return ok
}

// verifyTOTPWithStep verifies a 6-digit TOTP code within ±1 time step and returns the
// matched 30-second time-step counter so callers can reject replayed or older codes.
func verifyTOTPWithStep(secretBase32, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return 0, false
	}
	baseStep := now.Unix() / totpPeriodSeconds
	for delta := -totpSkewSteps; delta <= totpSkewSteps; delta++ {
		step := baseStep + int64(delta)
		if step < 0 {
			continue
		}
		ts := time.Unix(step*totpPeriodSeconds, 0).UTC()
		expected, err := ComputeTOTPAt(secretBase32, ts)
		if err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// BuildOTPAuthURI builds a standard otpauth://totp/ URI for authenticator apps.
func BuildOTPAuthURI(username, secretBase32 string) string {
	label := url.PathEscape(totpIssuer + ":" + username)
	q := url.Values{}
	q.Set("secret", secretBase32)
	q.Set("issuer", totpIssuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + label + "?" + q.Encode()
}

func generateRecoveryCodes() (plain []string, hashes []string, err error) {
	plain = make([]string, 0, recoveryCodeCount)
	hashes = make([]string, 0, recoveryCodeCount)
	for i := 0; i < recoveryCodeCount; i++ {
		var b [5]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, nil, err
		}
		code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])
		formatted := code[:4] + "-" + code[4:]
		plain = append(plain, formatted)
		hashes = append(hashes, tokenDigest(normalizeRecoveryCode(formatted)))
	}
	return plain, hashes, nil
}

func normalizeRecoveryCode(code string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
}

func (s *Service) verifyUserMFA(ctx context.Context, userID, totpCode, recoveryCode string) (enabled bool, ok bool, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()

	var (
		ciphertext   []byte
		recRaw       []byte
		lastUsedStep int64
	)
	err = tx.QueryRowContext(ctx, `
SELECT secret_ciphertext, enabled, recovery_hashes, coalesce(last_used_step, 0)
FROM iam_mfa WHERE user_id=$1 FOR UPDATE`, userID).
		Scan(&ciphertext, &enabled, &recRaw, &lastUsedStep)
	if errors.Is(err, sql.ErrNoRows) || !enabled {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	if strings.TrimSpace(totpCode) != "" {
		secretBytes, err := s.openSecret(ciphertext)
		if err != nil {
			return true, false, err
		}
		matchedStep, valid := verifyTOTPWithStep(string(secretBytes), totpCode, time.Now())
		if valid && matchedStep > lastUsedStep {
			if _, err := tx.ExecContext(ctx, `
UPDATE iam_mfa SET last_used_step=$2, updated_at=now() WHERE user_id=$1`, userID, matchedStep); err != nil {
				return true, false, err
			}
			if err := tx.Commit(); err != nil {
				return true, false, err
			}
			return true, true, nil
		}
	}
	if strings.TrimSpace(recoveryCode) != "" {
		digest := tokenDigest(normalizeRecoveryCode(recoveryCode))
		var hashes []string
		_ = json.Unmarshal(recRaw, &hashes)
		matchedIdx := -1
		for i, h := range hashes {
			if subtle.ConstantTimeCompare([]byte(h), []byte(digest)) == 1 {
				matchedIdx = i
				break
			}
		}
		if matchedIdx >= 0 {
			remaining := make([]string, 0, len(hashes)-1)
			remaining = append(remaining, hashes[:matchedIdx]...)
			remaining = append(remaining, hashes[matchedIdx+1:]...)
			nextJSON, _ := json.Marshal(remaining)
			if _, err := tx.ExecContext(ctx, `UPDATE iam_mfa SET recovery_hashes=$2, updated_at=now() WHERE user_id=$1`, userID, nextJSON); err != nil {
				return true, false, err
			}
			if err := accountEvent(ctx, tx, userID, userID, "auth.mfa.recovery_used"); err != nil {
				return true, false, err
			}
			if err := tx.Commit(); err != nil {
				return true, false, err
			}
			return true, true, nil
		}
	}
	return true, false, nil
}

func (s *Service) handleGetMyMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	cfg := s.loadAuthSettings(r.Context(), s.DB)
	required := false
	if cfg.EnforceAdminMFA {
		if isPA, err := s.isPlatformAdminUser(r.Context(), actor.ID); err == nil && isPA {
			required = true
		}
	}
	var enabled bool
	var recRaw []byte
	var verifiedAt sql.NullTime
	err := s.DB.QueryRowContext(r.Context(), `SELECT enabled, recovery_hashes, verified_at FROM iam_mfa WHERE user_id=$1`, actor.ID).
		Scan(&enabled, &recRaw, &verifiedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false, "required": required, "recoveryRemaining": 0,
		})
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	var hashes []string
	_ = json.Unmarshal(recRaw, &hashes)
	resp := map[string]any{
		"enabled":           enabled,
		"required":          required,
		"recoveryRemaining": len(hashes),
	}
	if verifiedAt.Valid {
		resp["verifiedAt"] = verifiedAt.Time
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleSetupMyMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var alreadyEnabled bool
	if err := s.DB.QueryRowContext(r.Context(), `SELECT enabled FROM iam_mfa WHERE user_id=$1`, actor.ID).Scan(&alreadyEnabled); err == nil && alreadyEnabled {
		fail(w, http.StatusConflict, "双因素认证已开启，如需重置请先停用")
		return
	}
	secret, err := GenerateTOTPSecret()
	if err != nil {
		internalError(w, err)
		return
	}
	sealed, err := s.sealSecret([]byte(secret))
	if err != nil {
		internalError(w, err)
		return
	}
	if _, err := s.DB.ExecContext(r.Context(), `
INSERT INTO iam_mfa(user_id, secret_ciphertext, enabled, recovery_hashes, last_used_step, updated_at)
VALUES($1,$2,false,'[]'::jsonb,0,now())
ON CONFLICT(user_id) DO UPDATE SET secret_ciphertext=EXCLUDED.secret_ciphertext, enabled=false, last_used_step=0, updated_at=now()`,
		actor.ID, sealed); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secret":     secret,
		"otpauthUri": BuildOTPAuthURI(actor.Username, secret),
		"digits":     totpDigits,
		"period":     totpPeriodSeconds,
	})
}

func (s *Service) handleEnableMyMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if !decodeLimit(w, r, &in, 4<<10) {
		return
	}
	var ciphertext []byte
	var enabled bool
	err := s.DB.QueryRowContext(r.Context(), `SELECT secret_ciphertext, enabled FROM iam_mfa WHERE user_id=$1`, actor.ID).
		Scan(&ciphertext, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnprocessableEntity, "请先生成双因素认证密钥")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if enabled {
		fail(w, http.StatusConflict, "双因素认证已处于开启状态")
		return
	}
	secretBytes, err := s.openSecret(ciphertext)
	if err != nil {
		internalError(w, err)
		return
	}
	matchedStep, valid := verifyTOTPWithStep(string(secretBytes), in.Code, time.Now())
	if !valid {
		fail(w, http.StatusUnprocessableEntity, "动态验证码无效或已过期")
		return
	}
	plainCodes, hashes, err := generateRecoveryCodes()
	if err != nil {
		internalError(w, err)
		return
	}
	hashesJSON, _ := json.Marshal(hashes)
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `
UPDATE iam_mfa SET enabled=true, recovery_hashes=$2, last_used_step=$3, verified_at=now(), updated_at=now()
WHERE user_id=$1`, actor.ID, hashesJSON, matchedStep); err != nil {
		internalError(w, err)
		return
	}
	if err := accountEvent(r.Context(), tx, actor.ID, actor.ID, "auth.mfa.enable"); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       true,
		"recoveryCodes": plainCodes,
	})
}

func (s *Service) handleDisableMyMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	cfg := s.loadAuthSettings(r.Context(), s.DB)
	if cfg.EnforceAdminMFA {
		if isPA, err := s.isPlatformAdminUser(r.Context(), actor.ID); err == nil && isPA {
			fail(w, http.StatusForbidden, "当前平台策略要求平台管理员必须开启双因素认证")
			return
		}
	}
	var in struct {
		Password     string `json:"password"`
		Code         string `json:"code"`
		RecoveryCode string `json:"recoveryCode"`
	}
	if !decodeLimit(w, r, &in, 8<<10) {
		return
	}
	var storedHash string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id=$1`, actor.ID).Scan(&storedHash); err != nil {
		internalError(w, err)
		return
	}
	if storedHash != "sso-managed" && !matchesAccountPassword(storedHash, in.Password) {
		fail(w, http.StatusForbidden, "当前密码不匹配")
		return
	}
	enabled, verified, err := s.verifyUserMFA(r.Context(), actor.ID, in.Code, in.RecoveryCode)
	if err != nil {
		internalError(w, err)
		return
	}
	if enabled && !verified {
		fail(w, http.StatusForbidden, "双因素动态验证码或恢复码无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_mfa WHERE user_id=$1`, actor.ID); err != nil {
		internalError(w, err)
		return
	}
	if err := accountEvent(r.Context(), tx, actor.ID, actor.ID, "auth.mfa.disable"); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
}

func (s *Service) handleAdminResetMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1)`, userID).Scan(&exists); err != nil {
		internalError(w, err)
		return
	}
	if !exists {
		fail(w, http.StatusNotFound, "账号不存在")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_mfa WHERE user_id=$1`, userID); err != nil {
		internalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id=$1`, userID); err != nil {
		internalError(w, err)
		return
	}
	if err := accountEvent(r.Context(), tx, actor.ID, userID, "auth.mfa.admin_reset"); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"reset": true})
}
