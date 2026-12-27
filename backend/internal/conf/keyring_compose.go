package conf

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"hiops/internal/keyring"
)

var confKeyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type auditKeyringJSON struct {
	Active string            `json:"active"`
	Legacy string            `json:"legacy,omitempty"`
	Keys   map[string]string `json:"keys"`
}

func composeCredentialKeySpec(activeRaw, prevRaw, activeID, prevID string) (string, error) {
	activeRaw = strings.TrimSpace(activeRaw)
	prevRaw = strings.TrimSpace(prevRaw)
	activeID = strings.TrimSpace(activeID)
	prevID = strings.TrimSpace(prevID)

	if activeRaw == "" {
		if prevRaw != "" {
			return "", errors.New("配置 security.credential_key_previous_file 时必须同时配置 security.credential_key_file")
		}
		return "", nil
	}
	if strings.HasPrefix(activeRaw, "{") {
		if prevRaw != "" {
			return "", errors.New("security.credential_key_file 已为密钥环 JSON 时不能同时设置 security.credential_key_previous_file")
		}
		if _, err := keyring.ParseSpec(activeRaw); err != nil {
			return "", fmt.Errorf("读取 HIOPS_SECURITY_CREDENTIAL_KEY_FILE 失败：%w", err)
		}
		return activeRaw, nil
	}
	// Single-key mode without explicit key ID or previous key: keep plain 64-hex string
	// so existing callers and tests comparing raw secret values stay unchanged.
	if prevRaw == "" && activeID == "" {
		if _, err := keyring.ParseSpec(activeRaw); err != nil {
			return "", errors.New("HIOPS_SECURITY_CREDENTIAL_KEY_FILE 内容必须为空、64 位十六进制（32 字节）密钥或有效的密钥环 JSON")
		}
		return activeRaw, nil
	}
	if prevRaw == "" {
		return keyring.EncodeSpec(activeID, map[string]string{activeID: activeRaw}, activeID)
	}
	if strings.HasPrefix(prevRaw, "{") {
		return "", errors.New("security.credential_key_previous_file 必须为单个 64 位十六进制密钥，不能嵌套密钥环 JSON")
	}
	if prevID == "" {
		prevID = keyring.DefaultKeyID
	}
	if activeID == "" {
		if prevID == "k2" {
			activeID = "k3"
		} else {
			activeID = "k2"
		}
	}
	if activeID == prevID {
		return "", errors.New("security.credential_key_id 与 security.credential_key_previous_id 不能相同")
	}
	return keyring.EncodeSpec(activeID, map[string]string{
		prevID:   prevRaw,
		activeID: activeRaw,
	}, prevID)
}

func composeAuditKeySpec(label, activeRaw, prevRaw, activeID, prevID string) (string, error) {
	activeRaw = strings.TrimSpace(activeRaw)
	prevRaw = strings.TrimSpace(prevRaw)
	activeID = strings.TrimSpace(activeID)
	prevID = strings.TrimSpace(prevID)

	if activeRaw == "" {
		if prevRaw != "" {
			return "", fmt.Errorf("配置旧审计密钥文件时必须同时配置 %s", label)
		}
		return "", nil
	}
	if strings.HasPrefix(activeRaw, "{") {
		if prevRaw != "" {
			return "", fmt.Errorf("%s 已为密钥环 JSON 时不能同时设置旧审计密钥文件", label)
		}
		if err := validateAuditKeyringJSON(label, activeRaw); err != nil {
			return "", err
		}
		return activeRaw, nil
	}
	if prevRaw == "" && activeID == "" {
		return activeRaw, nil
	}
	if prevRaw == "" {
		if !confKeyIDPattern.MatchString(activeID) {
			return "", fmt.Errorf("%s 密钥编号 %q 格式无效", label, activeID)
		}
		b, err := json.Marshal(auditKeyringJSON{
			Active: activeID,
			Legacy: activeID,
			Keys:   map[string]string{activeID: activeRaw},
		})
		return string(b), err
	}
	if strings.HasPrefix(prevRaw, "{") {
		return "", fmt.Errorf("%s 的旧密钥文件不能为密钥环 JSON", label)
	}
	if prevID == "" {
		prevID = "k1"
	}
	if activeID == "" {
		if prevID == "k2" {
			activeID = "k3"
		} else {
			activeID = "k2"
		}
	}
	if activeID == prevID {
		return "", errors.New("audit.hmac_key_id 与 audit.hmac_key_previous_id 不能相同")
	}
	if !confKeyIDPattern.MatchString(activeID) || !confKeyIDPattern.MatchString(prevID) {
		return "", errors.New("审计签名密钥编号只能用小写字母、数字和连字符，最长 32 个字符")
	}
	b, err := json.Marshal(auditKeyringJSON{
		Active: activeID,
		Legacy: prevID,
		Keys: map[string]string{
			prevID:   prevRaw,
			activeID: activeRaw,
		},
	})
	return string(b), err
}

func validateAuditKeyringJSON(label, raw string) error {
	var spec auditKeyringJSON
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return fmt.Errorf("%s 密钥环 JSON 格式无效（需包含 active 与 keys 字段）", label)
	}
	active := strings.TrimSpace(spec.Active)
	legacy := strings.TrimSpace(spec.Legacy)
	if active == "" || len(spec.Keys) == 0 {
		return fmt.Errorf("%s 密钥环缺少 active 或 keys 字段", label)
	}
	for id, v := range spec.Keys {
		if !confKeyIDPattern.MatchString(id) {
			return fmt.Errorf("%s 密钥编号 %q 只能用小写字母、数字和连字符，最长 32 个字符", label, id)
		}
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s 密钥 %s 不能为空", label, id)
		}
	}
	if _, ok := spec.Keys[active]; !ok {
		return fmt.Errorf("%s 当前密钥 %s 不在密钥列表里", label, active)
	}
	if legacy != "" {
		if _, ok := spec.Keys[legacy]; !ok {
			return fmt.Errorf("%s 旧格式密钥 %s 不在密钥列表里", label, legacy)
		}
	}
	return nil
}

func credentialKeySummary(path, spec string) string {
	if strings.TrimSpace(spec) == "" {
		return fileStatus(path, spec)
	}
	if kr, err := keyring.ParseSpec(spec); err == nil {
		ids := kr.KeyIDs()
		if len(ids) > 1 || kr.Active() != keyring.DefaultKeyID {
			return fmt.Sprintf("已配置(文件,active=%s,keys=%d)", kr.Active(), len(ids))
		}
	}
	return fileStatus(path, spec)
}

func auditKeySummary(path, spec string) string {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return fileStatus(path, spec)
	}
	if strings.HasPrefix(trimmed, "{") {
		var parsed auditKeyringJSON
		if json.Unmarshal([]byte(trimmed), &parsed) == nil && parsed.Active != "" {
			return fmt.Sprintf("已配置(文件,active=%s,keys=%d)", parsed.Active, len(parsed.Keys))
		}
	}
	return fileStatus(path, spec)
}
