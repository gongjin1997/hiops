package apicall

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/urlrule"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"

	"github.com/lib/pq"
)

var (
	ErrAPICallRuleNotFound     = errors.New("接口调用规则不存在")
	ErrAPICallRuleDeleted      = errors.New("接口调用规则不存在或已被删除")
	ErrCredentialSealFailed    = errors.New("凭据加密失败：请确认已配置有效的 64 位十六进制凭据加密密钥")
	ErrCredentialCiphertext    = errors.New("接口调用规则凭据密文损坏")
	ErrCredentialDecryptFailed = errors.New("无法解密接口调用规则凭据，请核对凭据加密密钥")
	ErrCredentialInvalid       = errors.New("接口调用规则凭据结构无效")
)

const (
	AuthTypeNone       = "none"
	AuthTypeBearer     = "bearer"
	AuthTypeBasic      = "basic"
	AuthTypeHMACSHA256 = "hmac_sha256"

	HiopsSignatureHeader = httpx.HiopsSignatureHeader
	HiopsDateHeader      = httpx.HiopsDateHeader
)

// APICallCredentials holds secret auth material for an API call rule.
// Credentials are encrypted at rest and never returned in API responses or written to logs.
type APICallCredentials struct {
	Token    string `json:"token,omitempty" label:"Bearer 令牌" writeOnly:"true"`
	Username string `json:"username,omitempty" label:"基本认证账号"`
	Password string `json:"password,omitempty" label:"基本认证密码" writeOnly:"true"`
	Secret   string `json:"secret,omitempty" label:"HMAC-SHA256 签名密钥" writeOnly:"true"`
}

// APICallRule is the sanitized view of a stored API call rule.
type APICallRule struct {
	ID             string `json:"id" label:"规则编号"`
	EnvID          string `json:"-"`
	Name           string `json:"name" label:"规则名称"`
	HTTPSPrefix    string `json:"httpsPrefix" label:"HTTPS 地址前缀"`
	AuthType       string `json:"authType" label:"认证方式" enum:"none,bearer,basic,hmac_sha256"`
	HasCredentials bool   `json:"hasCredentials" label:"是否已配置凭据"`
	CreatedBy      string `json:"createdBy,omitempty" label:"创建人"`
	CreatedAt      string `json:"createdAt,omitempty" label:"创建时间"`
	UpdatedBy      string `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt      string `json:"updatedAt,omitempty" label:"更新时间"`
}

// APICallRuleInput is the request payload for creating or updating an API call rule.
type APICallRuleInput struct {
	Name        string             `json:"name" label:"规则名称" required:"true" minLength:"1" maxLength:"64"`
	HTTPSPrefix string             `json:"httpsPrefix" label:"HTTPS 地址前缀" required:"true"`
	AuthType    string             `json:"authType" label:"认证方式" enum:"none,bearer,basic,hmac_sha256" desc:"留空默认 none"`
	Credentials APICallCredentials `json:"credentials" label:"认证凭据"`
}

// RuleSecretOwner binds the credentials of an API call rule to the rule.
func RuleSecretOwner(env, ruleID string) string {
	return "hiops-api-call-rule-v1:" + env + ":" + ruleID
}

func sanitizeRuleURLReason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return "地址格式不正确"
	}
	return err.Error()
}

// NormalizeInput validates and normalizes an API call rule payload.
func NormalizeInput(in *APICallRuleInput, requireCreds bool) error {
	var fe httpx.FieldErrors
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 {
		fe.Add("name", "接口调用规则名称不能为空且不超过 64 个字符")
	}
	prefix, err := urlrule.ParseHTTPSPrefix(in.HTTPSPrefix)
	if err != nil {
		fe.Add("httpsPrefix", "接口调用规则前缀无效："+sanitizeRuleURLReason(err))
	} else {
		in.HTTPSPrefix = prefix.String()
	}
	in.AuthType = strings.ToLower(strings.TrimSpace(in.AuthType))
	if in.AuthType == "" {
		in.AuthType = AuthTypeNone
	}
	switch in.AuthType {
	case AuthTypeNone:
		in.Credentials = APICallCredentials{}
	case AuthTypeBearer:
		in.Credentials = APICallCredentials{Token: strings.TrimSpace(in.Credentials.Token)}
		if requireCreds && in.Credentials.Token == "" {
			fe.Add("credentials.token", "Bearer 令牌认证必须提供有效令牌")
		} else if strings.ContainsAny(in.Credentials.Token, "\r\n\x00") {
			fe.Add("credentials.token", "Bearer 令牌格式无效")
		}
	case AuthTypeBasic:
		in.Credentials = APICallCredentials{
			Username: strings.TrimSpace(in.Credentials.Username),
			Password: in.Credentials.Password,
		}
		if requireCreds && in.Credentials.Username == "" {
			fe.Add("credentials.username", "基本认证必须提供账号与密码")
		}
		if requireCreds && in.Credentials.Password == "" {
			fe.Add("credentials.password", "基本认证必须提供账号与密码")
		}
		if strings.ContainsAny(in.Credentials.Username, "\r\n\x00") {
			fe.Add("credentials.username", "基本认证账号或密码包含非法字符")
		}
		if strings.ContainsAny(in.Credentials.Password, "\r\n\x00") {
			fe.Add("credentials.password", "基本认证账号或密码包含非法字符")
		}
	case AuthTypeHMACSHA256:
		in.Credentials = APICallCredentials{Secret: in.Credentials.Secret}
		if requireCreds && in.Credentials.Secret == "" {
			fe.Add("credentials.secret", "HMAC-SHA256 认证必须提供签名密钥")
		} else if strings.ContainsRune(in.Credentials.Secret, '\x00') {
			fe.Add("credentials.secret", "HMAC-SHA256 密钥格式无效")
		}
	default:
		fe.Add("authType", "认证方式仅支持 none、bearer、basic、hmac_sha256")
	}
	return fe.Err()
}

// SealCredentials encrypts rule auth material with env+rule AAD.
func SealCredentials(credentialKey, env, ruleID, authType string, creds APICallCredentials) (string, error) {
	if authType == AuthTypeNone {
		return "", nil
	}
	raw, err := json.Marshal(creds)
	if err != nil {
		return "", err
	}
	sealed, err := keyring.SealCredential(credentialKey, RuleSecretOwner(env, ruleID), string(raw))
	if err != nil {
		return "", ErrCredentialSealFailed
	}
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// OpenCredentials decrypts rule auth material strictly in memory.
func OpenCredentials(credentialKey, env, ruleID, authType, encoded string) (APICallCredentials, error) {
	var creds APICallCredentials
	if authType == AuthTypeNone || strings.TrimSpace(encoded) == "" {
		return creds, nil
	}
	rawSealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return creds, ErrCredentialCiphertext
	}
	clearJSON, err := keyring.OpenCredential(credentialKey, RuleSecretOwner(env, ruleID), rawSealed)
	if err != nil {
		return creds, ErrCredentialDecryptFailed
	}
	if err := json.Unmarshal([]byte(clearJSON), &creds); err != nil {
		return creds, ErrCredentialInvalid
	}
	return creds, nil
}

func ListAPICallRulesTx(ctx context.Context, tx *sql.Tx, env string) ([]APICallRule, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, environment_id, name, https_prefix, auth_type, credentials_encrypted<>'', created_by, created_at, updated_by, updated_at
 FROM env_api_call_rules WHERE environment_id=$1 AND deleted_at IS NULL ORDER BY name, id`, env)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]APICallRule, 0)
	for rows.Next() {
		var r APICallRule
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&r.ID, &r.EnvID, &r.Name, &r.HTTPSPrefix, &r.AuthType, &r.HasCredentials, &r.CreatedBy, &createdAt, &r.UpdatedBy, &updatedAt); err != nil {
			return nil, err
		}
		r.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		r.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		out = append(out, r)
	}
	return out, rows.Err()
}

func GetAPICallRuleTx(ctx context.Context, tx *sql.Tx, env, ruleID string) (APICallRule, error) {
	var r APICallRule
	var createdAt, updatedAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, environment_id, name, https_prefix, auth_type, credentials_encrypted<>'', created_by, created_at, updated_by, updated_at
 FROM env_api_call_rules WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, env, ruleID).
		Scan(&r.ID, &r.EnvID, &r.Name, &r.HTTPSPrefix, &r.AuthType, &r.HasCredentials, &r.CreatedBy, &createdAt, &r.UpdatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrAPICallRuleNotFound
	}
	if err != nil {
		return r, err
	}
	r.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	r.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return r, nil
}

func CreateAPICallRuleTx(ctx context.Context, tx *sql.Tx, env, actor, credentialKey string, in APICallRuleInput) (APICallRule, error) {
	if err := NormalizeInput(&in, true); err != nil {
		return APICallRule{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_api_call_rules WHERE environment_id=$1 AND name=$2 AND deleted_at IS NULL)`, env, in.Name).Scan(&duplicate); err != nil {
		return APICallRule{}, err
	}
	if duplicate {
		var fe httpx.FieldErrors
		fe.Add("name", "本环境接口调用规则名称已存在："+in.Name)
		return APICallRule{}, fe.Err()
	}
	id := store.UID()
	sealed, err := SealCredentials(credentialKey, env, id, in.AuthType, in.Credentials)
	if err != nil {
		return APICallRule{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_api_call_rules
 (id, environment_id, name, https_prefix, auth_type, credentials_encrypted, created_by, updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$7)`, id, env, in.Name, in.HTTPSPrefix, in.AuthType, sealed, actor); err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			var fe httpx.FieldErrors
			fe.Add("name", "本环境接口调用规则名称已存在："+in.Name)
			return APICallRule{}, fe.Err()
		}
		return APICallRule{}, err
	}
	return GetAPICallRuleTx(ctx, tx, env, id)
}

func UpdateAPICallRuleTx(ctx context.Context, tx *sql.Tx, env, ruleID, actor, credentialKey string, in APICallRuleInput) (APICallRule, error) {
	var existingAuth, existingEnc string
	err := tx.QueryRowContext(ctx, `SELECT auth_type, credentials_encrypted FROM env_api_call_rules WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, env, ruleID).
		Scan(&existingAuth, &existingEnc)
	if errors.Is(err, sql.ErrNoRows) {
		return APICallRule{}, ErrAPICallRuleNotFound
	}
	if err != nil {
		return APICallRule{}, err
	}
	hasNewCreds := in.Credentials.Token != "" || in.Credentials.Username != "" || in.Credentials.Password != "" || in.Credentials.Secret != ""
	requireCreds := in.AuthType != AuthTypeNone && (existingAuth != in.AuthType || existingEnc == "" || hasNewCreds)
	if err := NormalizeInput(&in, requireCreds); err != nil {
		return APICallRule{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_api_call_rules WHERE environment_id=$1 AND name=$2 AND id<>$3 AND deleted_at IS NULL)`, env, in.Name, ruleID).Scan(&duplicate); err != nil {
		return APICallRule{}, err
	}
	if duplicate {
		var fe httpx.FieldErrors
		fe.Add("name", "本环境接口调用规则名称已存在："+in.Name)
		return APICallRule{}, fe.Err()
	}
	sealed := existingEnc
	if in.AuthType == AuthTypeNone {
		sealed = ""
	} else if hasNewCreds || existingAuth != in.AuthType || existingEnc == "" {
		sealed, err = SealCredentials(credentialKey, env, ruleID, in.AuthType, in.Credentials)
		if err != nil {
			return APICallRule{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE env_api_call_rules
 SET name=$3, https_prefix=$4, auth_type=$5, credentials_encrypted=$6, updated_by=$7, updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, env, ruleID, in.Name, in.HTTPSPrefix, in.AuthType, sealed, actor); err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			var fe httpx.FieldErrors
			fe.Add("name", "本环境接口调用规则名称已存在："+in.Name)
			return APICallRule{}, fe.Err()
		}
		return APICallRule{}, err
	}
	return GetAPICallRuleTx(ctx, tx, env, ruleID)
}

// DeleteAPICallRuleTx marks a rule deleted (D61): readers skip it, its name
// can be reused, and the sealed credentials are cleared.
func DeleteAPICallRuleTx(ctx context.Context, tx *sql.Tx, env, ruleID, actor string) error {
	res, err := tx.ExecContext(ctx, `UPDATE env_api_call_rules SET deleted_at=now(), deleted_by=$3, credentials_encrypted=''
 WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, env, ruleID, actor)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAPICallRuleNotFound
	}
	return nil
}

// LoadAPICallRuleAuthTx fetches and decrypts a rule's credentials strictly in memory.
func LoadAPICallRuleAuthTx(ctx context.Context, tx *sql.Tx, env, ruleID, credentialKey string) (authType string, creds APICallCredentials, err error) {
	var enc string
	err = tx.QueryRowContext(ctx, `SELECT auth_type, credentials_encrypted FROM env_api_call_rules WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, env, ruleID).
		Scan(&authType, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", APICallCredentials{}, ErrAPICallRuleDeleted
	}
	if err != nil {
		return "", APICallCredentials{}, err
	}
	creds, err = OpenCredentials(credentialKey, env, ruleID, authType, enc)
	return authType, creds, err
}

// SignHiopsHMACSHA256 computes X-Hiops-Date and X-Hiops-Signature per 方案 5.7.
func SignHiopsHMACSHA256(req *http.Request, body []byte, secret string, now time.Time) (dateHeader, sigHex string) {
	return httpx.SignHiopsHMACSHA256(req, body, secret, now)
}

// ApplyAPICallAuth applies one of the four platform auth modes (none, bearer, basic, hmac_sha256)
// directly to req headers in memory.
func ApplyAPICallAuth(req *http.Request, body []byte, authType string, creds APICallCredentials, now time.Time) error {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "", AuthTypeNone:
		return nil
	case AuthTypeBearer:
		if strings.TrimSpace(creds.Token) == "" {
			return errors.New("Bearer 令牌凭据缺失")
		}
		req.Header.Set("Authorization", "Bearer "+creds.Token)
		return nil
	case AuthTypeBasic:
		if creds.Username == "" || creds.Password == "" {
			return errors.New("基本认证凭据缺失")
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(creds.Username + ":" + creds.Password))
		req.Header.Set("Authorization", "Basic "+encoded)
		return nil
	case AuthTypeHMACSHA256:
		if creds.Secret == "" {
			return errors.New("HMAC-SHA256 签名密钥缺失")
		}
		dateHdr, sigHex := SignHiopsHMACSHA256(req, body, creds.Secret, now)
		req.Header.Set(HiopsDateHeader, dateHdr)
		req.Header.Set(HiopsSignatureHeader, sigHex)
		return nil
	default:
		return fmt.Errorf("不支持的接口认证方式: %s", authType)
	}
}
