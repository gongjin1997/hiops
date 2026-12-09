package deploy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/objectstore"
)

const (
	AuthTypeNone       = "none"
	AuthTypeBearer     = "bearer"
	AuthTypeBasic      = "basic"
	AuthTypeHMACSHA256 = "hmac_sha256"

	HiopsSignatureHeader = "X-Hiops-Signature"
	HiopsDateHeader      = "X-Hiops-Date"

	SendAPIAuthMigrationRequired = "需重新配置认证"
)

// APICallRuleSchema defines the per-environment deploy_api_call_rules table (P3-09, 方案 5.7).
const APICallRuleSchema = `
CREATE TABLE IF NOT EXISTS deploy_api_call_rules (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 name text NOT NULL,
 https_prefix text NOT NULL,
 auth_type text NOT NULL CHECK (auth_type IN ('none','bearer','basic','hmac_sha256')),
 credentials_encrypted text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (app_id, name)
);
CREATE INDEX IF NOT EXISTS deploy_api_call_rules_app_prefix ON deploy_api_call_rules(app_id, https_prefix);
`

// APICallCredentials holds secret auth material for an API call rule.
// Credentials are encrypted at rest and never returned in API responses or written to logs.
type APICallCredentials struct {
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Secret   string `json:"secret,omitempty"`
}

// APICallRule is the sanitized view of a stored API call rule.
type APICallRule struct {
	ID             string `json:"id"`
	AppID          string `json:"appId"`
	Name           string `json:"name"`
	HTTPSPrefix    string `json:"httpsPrefix"`
	AuthType       string `json:"authType"`
	HasCredentials bool   `json:"hasCredentials"`
	CreatedBy      string `json:"createdBy,omitempty"`
	CreatedAt      string `json:"createdAt,omitempty"`
	UpdatedBy      string `json:"updatedBy,omitempty"`
	UpdatedAt      string `json:"updatedAt,omitempty"`
}

// APICallRuleInput is the request payload for creating or updating an API call rule.
type APICallRuleInput struct {
	Name        string             `json:"name"`
	HTTPSPrefix string             `json:"httpsPrefix"`
	AuthType    string             `json:"authType"`
	Credentials APICallCredentials `json:"credentials"`
}

func apiCallRulesTableExists(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('deploy_api_call_rules') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func apiCallRuleAAD(app, ruleID string) string {
	return "hiops-api-call-rule-v1:" + app + ":" + ruleID
}

func normalizeAPICallRuleInput(in *APICallRuleInput, requireCreds bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 {
		return modelError("接口调用规则名称不能为空且不超过 64 个字符")
	}
	in.HTTPSPrefix = strings.TrimSpace(in.HTTPSPrefix)
	u, err := url.Parse(in.HTTPSPrefix)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.EscapedPath(), "..") {
		return modelError("接口调用规则前缀须为有效的 HTTPS 地址且不能包含凭据、查询参数或路径穿越")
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
			return modelError("Bearer 令牌认证必须提供有效令牌")
		}
		if strings.ContainsAny(in.Credentials.Token, "\r\n\x00") {
			return modelError("Bearer 令牌格式无效")
		}
	case AuthTypeBasic:
		in.Credentials = APICallCredentials{
			Username: strings.TrimSpace(in.Credentials.Username),
			Password: in.Credentials.Password,
		}
		if requireCreds && (in.Credentials.Username == "" || in.Credentials.Password == "") {
			return modelError("基本认证必须提供账号与密码")
		}
		if strings.ContainsAny(in.Credentials.Username+in.Credentials.Password, "\r\n\x00") {
			return modelError("基本认证账号或密码包含非法字符")
		}
	case AuthTypeHMACSHA256:
		in.Credentials = APICallCredentials{Secret: in.Credentials.Secret}
		if requireCreds && in.Credentials.Secret == "" {
			return modelError("HMAC-SHA256 认证必须提供签名密钥")
		}
		if strings.ContainsRune(in.Credentials.Secret, '\x00') {
			return modelError("HMAC-SHA256 密钥格式无效")
		}
	default:
		return modelError("认证方式仅支持 none、bearer、basic、hmac_sha256")
	}
	return nil
}

func sealAPICallCredentials(credentialKey, app, ruleID, authType string, creds APICallCredentials) (string, error) {
	if authType == AuthTypeNone {
		return "", nil
	}
	raw, err := json.Marshal(creds)
	if err != nil {
		return "", err
	}
	sealed, err := objectstore.SealCredential(credentialKey, apiCallRuleAAD(app, ruleID), string(raw))
	if err != nil {
		return "", modelError("凭据加密失败：请确认已配置有效的 64 位十六进制凭据加密密钥")
	}
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func openAPICallCredentials(credentialKey, app, ruleID, authType, encoded string) (APICallCredentials, error) {
	var creds APICallCredentials
	if authType == AuthTypeNone || strings.TrimSpace(encoded) == "" {
		return creds, nil
	}
	rawSealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return creds, modelError("接口调用规则凭据密文损坏")
	}
	clearJSON, err := objectstore.OpenCredential(credentialKey, apiCallRuleAAD(app, ruleID), rawSealed)
	if err != nil {
		return creds, modelError("无法解密接口调用规则凭据，请核对凭据加密密钥")
	}
	if err := json.Unmarshal([]byte(clearJSON), &creds); err != nil {
		return creds, modelError("接口调用规则凭据结构无效")
	}
	return creds, nil
}

func ListAPICallRulesTx(ctx context.Context, tx *sql.Tx, app string) ([]APICallRule, error) {
	if !apiCallRulesTableExists(ctx, tx) {
		return []APICallRule{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, app_id, name, https_prefix, auth_type, credentials_encrypted<>'', created_by, created_at, updated_by, updated_at
 FROM deploy_api_call_rules WHERE app_id=$1 ORDER BY name, id`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]APICallRule, 0)
	for rows.Next() {
		var r APICallRule
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&r.ID, &r.AppID, &r.Name, &r.HTTPSPrefix, &r.AuthType, &r.HasCredentials, &r.CreatedBy, &createdAt, &r.UpdatedBy, &updatedAt); err != nil {
			return nil, err
		}
		r.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		r.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		out = append(out, r)
	}
	return out, rows.Err()
}

func GetAPICallRuleTx(ctx context.Context, tx *sql.Tx, app, ruleID string) (APICallRule, error) {
	var r APICallRule
	var createdAt, updatedAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, app_id, name, https_prefix, auth_type, credentials_encrypted<>'', created_by, created_at, updated_by, updated_at
 FROM deploy_api_call_rules WHERE app_id=$1 AND id=$2`, app, ruleID).
		Scan(&r.ID, &r.AppID, &r.Name, &r.HTTPSPrefix, &r.AuthType, &r.HasCredentials, &r.CreatedBy, &createdAt, &r.UpdatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, modelError("接口调用规则不存在")
	}
	if err != nil {
		return r, err
	}
	r.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	r.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return r, nil
}

func CreateAPICallRuleTx(ctx context.Context, tx *sql.Tx, app, actor, credentialKey string, in APICallRuleInput) (APICallRule, error) {
	if !apiCallRulesTableExists(ctx, tx) {
		return APICallRule{}, modelError("接口调用规则表尚未初始化")
	}
	if err := normalizeAPICallRuleInput(&in, true); err != nil {
		return APICallRule{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_api_call_rules WHERE app_id=$1 AND name=$2)`, app, in.Name).Scan(&duplicate); err != nil {
		return APICallRule{}, err
	}
	if duplicate {
		return APICallRule{}, modelError("同应用内接口调用规则名称已存在: " + in.Name)
	}
	id := uuid()
	sealed, err := sealAPICallCredentials(credentialKey, app, id, in.AuthType, in.Credentials)
	if err != nil {
		return APICallRule{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_api_call_rules
 (id, app_id, name, https_prefix, auth_type, credentials_encrypted, created_by, updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$7)`, id, app, in.Name, in.HTTPSPrefix, in.AuthType, sealed, actor); err != nil {
		return APICallRule{}, err
	}
	return GetAPICallRuleTx(ctx, tx, app, id)
}

func UpdateAPICallRuleTx(ctx context.Context, tx *sql.Tx, app, ruleID, actor, credentialKey string, in APICallRuleInput) (APICallRule, error) {
	if !apiCallRulesTableExists(ctx, tx) {
		return APICallRule{}, modelError("接口调用规则表尚未初始化")
	}
	var existingAuth, existingEnc string
	err := tx.QueryRowContext(ctx, `SELECT auth_type, credentials_encrypted FROM deploy_api_call_rules WHERE app_id=$1 AND id=$2`, app, ruleID).
		Scan(&existingAuth, &existingEnc)
	if errors.Is(err, sql.ErrNoRows) {
		return APICallRule{}, modelError("接口调用规则不存在")
	}
	if err != nil {
		return APICallRule{}, err
	}
	hasNewCreds := in.Credentials.Token != "" || in.Credentials.Username != "" || in.Credentials.Password != "" || in.Credentials.Secret != ""
	requireCreds := in.AuthType != AuthTypeNone && (existingAuth != in.AuthType || existingEnc == "" || hasNewCreds)
	if err := normalizeAPICallRuleInput(&in, requireCreds); err != nil {
		return APICallRule{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_api_call_rules WHERE app_id=$1 AND name=$2 AND id<>$3)`, app, in.Name, ruleID).Scan(&duplicate); err != nil {
		return APICallRule{}, err
	}
	if duplicate {
		return APICallRule{}, modelError("同应用内接口调用规则名称已存在: " + in.Name)
	}
	sealed := existingEnc
	if in.AuthType == AuthTypeNone {
		sealed = ""
	} else if hasNewCreds || existingAuth != in.AuthType || existingEnc == "" {
		sealed, err = sealAPICallCredentials(credentialKey, app, ruleID, in.AuthType, in.Credentials)
		if err != nil {
			return APICallRule{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploy_api_call_rules
 SET name=$3, https_prefix=$4, auth_type=$5, credentials_encrypted=$6, updated_by=$7, updated_at=now()
 WHERE app_id=$1 AND id=$2`, app, ruleID, in.Name, in.HTTPSPrefix, in.AuthType, sealed, actor); err != nil {
		return APICallRule{}, err
	}
	return GetAPICallRuleTx(ctx, tx, app, ruleID)
}

func DeleteAPICallRuleTx(ctx context.Context, tx *sql.Tx, app, ruleID string) error {
	if !apiCallRulesTableExists(ctx, tx) {
		return modelError("接口调用规则表尚未初始化")
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM deploy_api_call_rules WHERE app_id=$1 AND id=$2`, app, ruleID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return modelError("接口调用规则不存在")
	}
	return nil
}

// MatchAPICallRuleTx finds the longest-prefix HTTPS rule matching targetURL for app.
func MatchAPICallRuleTx(ctx context.Context, tx *sql.Tx, app, targetURL string) (APICallRule, bool, error) {
	if !apiCallRulesTableExists(ctx, tx) {
		return APICallRule{}, false, nil
	}
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil || strings.Contains(u.EscapedPath(), "..") {
		return APICallRule{}, false, nil
	}
	rules, err := ListAPICallRulesTx(ctx, tx, app)
	if err != nil {
		return APICallRule{}, false, err
	}
	var best APICallRule
	found := false
	for _, r := range rules {
		if strings.HasPrefix(targetURL, r.HTTPSPrefix) {
			if !found || len(r.HTTPSPrefix) > len(best.HTTPSPrefix) {
				best = r
				found = true
			}
		}
	}
	return best, found, nil
}

// ValidateSendAPIStepRuleAtSaveTx checks at template save time that a sendAPI step's URL
// matches at least one configured API call rule for app.
func ValidateSendAPIStepRuleAtSaveTx(ctx context.Context, tx *sql.Tx, app, apiURL string) error {
	if !apiCallRulesTableExists(ctx, tx) {
		return nil
	}
	apiURL = strings.TrimSpace(apiURL)
	if apiURL == "" {
		return modelError("sendAPI 步骤缺少有效 apiUrl")
	}
	if !strings.Contains(apiURL, "${") {
		if _, matched, err := MatchAPICallRuleTx(ctx, tx, app, apiURL); err != nil {
			return err
		} else if !matched {
			return modelError("接口地址未匹配当前环境的任何接口调用规则，请前往「环境管理 › 接口调用」配置 HTTPS 规则后再保存")
		}
		return nil
	}
	// Parameterized URL: verify static prefix against configured rules.
	staticPrefix, _, _ := strings.Cut(apiURL, "${")
	rules, err := ListAPICallRulesTx(ctx, tx, app)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return modelError("当前环境尚未配置接口调用规则，请前往「环境管理 › 接口调用」配置规则后再保存")
	}
	if staticPrefix == "" {
		return nil
	}
	if len(staticPrefix) >= 8 && !strings.HasPrefix(strings.ToLower(staticPrefix), "https://") {
		return modelError("接口调用规则仅支持 HTTPS 地址")
	}
	for _, r := range rules {
		if strings.HasPrefix(staticPrefix, r.HTTPSPrefix) || strings.HasPrefix(r.HTTPSPrefix, staticPrefix) {
			return nil
		}
	}
	return modelError("接口地址前缀未匹配当前环境的任何接口调用规则，请前往「环境管理 › 接口调用」配置规则后再保存")
}

// LoadAPICallRuleAuthTx fetches and decrypts a rule's credentials strictly in memory.
func LoadAPICallRuleAuthTx(ctx context.Context, tx *sql.Tx, app, ruleID, credentialKey string) (authType string, creds APICallCredentials, err error) {
	var enc string
	err = tx.QueryRowContext(ctx, `SELECT auth_type, credentials_encrypted FROM deploy_api_call_rules WHERE app_id=$1 AND id=$2`, app, ruleID).
		Scan(&authType, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", APICallCredentials{}, modelError("接口调用规则不存在或已被删除")
	}
	if err != nil {
		return "", APICallCredentials{}, err
	}
	creds, err = openAPICallCredentials(credentialKey, app, ruleID, authType, enc)
	return authType, creds, err
}

// CanonicalHiopsHMACString constructs the 5-line canonical signing string defined in 方案 5.7.
func CanonicalHiopsHMACString(method string, u *url.URL, body []byte, dateRFC3339 string) string {
	canonicalMethod := strings.ToUpper(strings.TrimSpace(method))
	if canonicalMethod == "" {
		canonicalMethod = http.MethodGet
	}
	canonicalPath := "/"
	if u != nil && u.EscapedPath() != "" {
		canonicalPath = u.EscapedPath()
	}
	canonicalQuery := ""
	if u != nil {
		q := u.Query()
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			vals := slices.Clone(q[k])
			sort.Strings(vals)
			for _, v := range vals {
				parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
			}
		}
		canonicalQuery = strings.Join(parts, "&")
	}
	bodySum := sha256.Sum256(body)
	return strings.Join([]string{
		canonicalMethod,
		canonicalPath,
		canonicalQuery,
		hex.EncodeToString(bodySum[:]),
		dateRFC3339,
	}, "\n")
}

// SignHiopsHMACSHA256 computes X-Hiops-Date and X-Hiops-Signature per 方案 5.7.
func SignHiopsHMACSHA256(req *http.Request, body []byte, secret string, now time.Time) (dateHeader, sigHex string) {
	dateHeader = now.UTC().Truncate(time.Second).Format(time.RFC3339)
	canonical := CanonicalHiopsHMACString(req.Method, req.URL, body, dateHeader)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	sigHex = hex.EncodeToString(mac.Sum(nil))
	return dateHeader, sigHex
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
