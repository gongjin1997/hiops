package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

func ValidCloudComputeID(id string) bool {
	return len(id) <= 255 && GroupKey.MatchString(id)
}

func ResourceNetworkID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func RemoveInstallLoginFields(data Document, removed map[string]bool, keys ...string) bool {
	changed := false
	for _, key := range keys {
		value, exists := data[key]
		if !exists {
			continue
		}
		if expression, ok := value.(string); ok && removed != nil {
			for _, match := range ParameterRegex.FindAllStringSubmatch(expression, -1) {
				removed[match[1]] = true
			}
		}
		delete(data, key)
		changed = true
	}
	return changed
}

func ReadIACHosts(raw any) ([]string, error) {
	hosts, ok := raw.([]any)
	if !ok || len(hosts) == 0 || len(hosts) > 100 {
		return nil, ModelError("执行主机须为有效列表")
	}
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, item := range hosts {
		host, ok := item.(string)
		if !ok || !ValidCloudComputeID(host) || seen[host] {
			return nil, ModelError("主机名称无效或重复")
		}
		seen[host] = true
		out = append(out, host)
	}
	return out, nil
}

func DefaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// IsBuiltinScriptStep reports whether kind is one of the 10 built-in
// ScriptSteps (addGroup/delGroup/addUser/delUser/updateUser) or
// FileSteps (copyFile/deleteFile/sedProfile/uncompress/updatePermissions).
func IsBuiltinScriptStep(kind string) bool {
	switch kind {
	case "addGroup", "delGroup", "addUser", "delUser", "updateUser",
		"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
		return true
	}
	return false
}
