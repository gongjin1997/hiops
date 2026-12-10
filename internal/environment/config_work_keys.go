package environment

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errConfigEnvironmentWorkKeys = errors.New("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 必须为环境 ID 到 16、24 或 32 字节 AES 工作密钥的 JSON 对象")

// ParseConfigEnvironmentWorkKeys decodes deployment-only environment config work keys.
func ParseConfigEnvironmentWorkKeys(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if !utf8.ValidString(raw) {
		return nil, errConfigEnvironmentWorkKeys
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, errConfigEnvironmentWorkKeys
	}
	keys := make(map[string]string)
	for decoder.More() {
		token, err := decoder.Token()
		id, ok := token.(string)
		if err != nil || !ok || keys[id] != "" || !ValidConfigEnvironmentID(id) {
			return nil, errConfigEnvironmentWorkKeys
		}
		var key string
		if decoder.Decode(&key) != nil || !ValidConfigEnvironmentKey(key) {
			return nil, errConfigEnvironmentWorkKeys
		}
		keys[id] = key
	}
	if closeTok, err := decoder.Token(); err != nil || closeTok != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return nil, errConfigEnvironmentWorkKeys
	}
	return keys, nil
}

// ValidConfigEnvironmentID reports whether id is a valid environment identifier for work keys.
func ValidConfigEnvironmentID(id string) bool {
	return ValidPageEnvironment(id) && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

// ValidConfigEnvironmentKey reports whether key has a valid AES key length (16, 24, or 32 bytes).
func ValidConfigEnvironmentKey(key string) bool {
	return len(key) == 16 || len(key) == 24 || len(key) == 32
}

// BindInstalledConfigWorkKey validates per-environment config work keys and resolves the installed environment key.
func BindInstalledConfigWorkKey(installed, defaultInstalled string, workKey *string, envKeys map[string]string) error {
	if installed == "" {
		installed = defaultInstalled
	}
	for id, key := range envKeys {
		if !ValidConfigEnvironmentID(id) || !ValidConfigEnvironmentKey(key) {
			return errConfigEnvironmentWorkKeys
		}
	}
	if selected := envKeys[installed]; selected != "" {
		if workKey != nil {
			if previous := *workKey; previous != "" && previous != selected {
				return errors.New("安装环境的 HIOPS_SECURITY_CONFIG_WORK_KEY_FILE 与 HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 登记冲突")
			}
			*workKey = selected
		}
	}
	return nil
}

// ConfigWorkKeyForEnvironment returns the config work key bound strictly to id with no fallback.
func ConfigWorkKeyForEnvironment(installed, id, installedKey string, envKeys map[string]string) string {
	if id == installed {
		return installedKey
	}
	return envKeys[id]
}
