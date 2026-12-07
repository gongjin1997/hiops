package platform

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errConfigEnvironmentWorkKeys = errors.New("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 必须为环境 ID 到 16、24 或 32 字节 AES 工作密钥的 JSON 对象")

// ConfigureConfigEnvironmentWorkKeys decodes deployment-only settings. The
// selected environment gets only its own key and no default key fallback.
func (options *Options) ConfigureConfigEnvironmentWorkKeys(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return options.bindInstalledConfigWorkKey()
	}
	if !utf8.ValidString(raw) {
		return errConfigEnvironmentWorkKeys
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return errConfigEnvironmentWorkKeys
	}
	keys := make(map[string]string)
	for decoder.More() {
		token, err := decoder.Token()
		id, ok := token.(string)
		if err != nil || !ok || keys[id] != "" || !validConfigEnvironmentID(id) {
			return errConfigEnvironmentWorkKeys
		}
		var key string
		if decoder.Decode(&key) != nil || !validConfigEnvironmentKey(key) {
			return errConfigEnvironmentWorkKeys
		}
		keys[id] = key
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return errConfigEnvironmentWorkKeys
	}
	options.ConfigEnvironmentWorkKeys = keys
	return options.bindInstalledConfigWorkKey()
}

func validConfigEnvironmentID(id string) bool {
	return validPageEnvironment(id) && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

func validConfigEnvironmentKey(key string) bool {
	return len(key) == 16 || len(key) == 24 || len(key) == 32
}

func (options *Options) bindInstalledConfigWorkKey() error {
	installed := options.LegacyProject
	if installed == "" {
		installed = defaultInstalledEnvironment
	}
	for id, key := range options.ConfigEnvironmentWorkKeys {
		if !validConfigEnvironmentID(id) || !validConfigEnvironmentKey(key) {
			return errConfigEnvironmentWorkKeys
		}
	}
	if selected := options.ConfigEnvironmentWorkKeys[installed]; selected != "" {
		if previous := options.ConfigCenter.WorkKey; previous != "" && previous != selected {
			return errors.New("安装环境的 HIOPS_SECURITY_CONFIG_WORK_KEY_FILE 与 HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 登记冲突")
		}
		options.ConfigCenter.WorkKey = selected
	}
	return nil
}

func (s *Server) environmentConfigWorkKey(id string) string {
	root := s.platformServer()
	if id == root.legacyProject() {
		return root.options.ConfigCenter.WorkKey
	}
	return root.options.ConfigEnvironmentWorkKeys[id]
}
