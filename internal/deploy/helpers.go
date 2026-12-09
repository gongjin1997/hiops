package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const maxScriptOutputNames = 32

var saltVariable = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

func validCloudComputeID(id string) bool {
	return len(id) <= 255 && groupKey.MatchString(id)
}

func resourceNetworkID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func objectField(in document, key string) document {
	v, _ := in[key].(map[string]any)
	return v
}

func fieldAlias(doc document, first, second string) string {
	if value := doc.string(first); value != "" {
		return value
	}
	return doc.string(second)
}

func removeInstallLoginFields(data document, removed map[string]bool, keys ...string) bool {
	changed := false
	for _, key := range keys {
		value, exists := data[key]
		if !exists {
			continue
		}
		if expression, ok := value.(string); ok && removed != nil {
			for _, match := range parameter.FindAllStringSubmatch(expression, -1) {
				removed[match[1]] = true
			}
		}
		delete(data, key)
		changed = true
	}
	return changed
}

func readIACHosts(raw any) ([]string, error) {
	hosts, ok := raw.([]any)
	if !ok || len(hosts) == 0 || len(hosts) > 100 {
		return nil, modelError("执行主机须为有效列表")
	}
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, item := range hosts {
		host, ok := item.(string)
		if !ok || !validCloudComputeID(host) || seen[host] {
			return nil, modelError("主机名称无效或重复")
		}
		seen[host] = true
		out = append(out, host)
	}
	return out, nil
}

func validIACDirectSource(raw string) bool {
	if len(raw) == 0 || len(raw) > 4096 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\r\n\\#") {
		return false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	return u.Path != "" && u.Path != "/"
}

func validIACScriptOutputNames(names []string) bool {
	if len(names) > maxScriptOutputNames {
		return false
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > 128 || !saltVariable.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func iacScriptDigest(content string) string {
	v := sha256.Sum256([]byte(content))
	return hex.EncodeToString(v[:])
}

func iacScriptRegistrationOutputs(names []string) string {
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	return resourceNetworkID(ordered...)
}

func deploymentDriver(job document) string {
	return job.string("pluginType")
}
