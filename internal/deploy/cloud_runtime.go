package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxScriptOutputNames = 32

var (
	saltVariable      = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
	errPackageNotSent = errors.New("部署操作未交付")
)

// CloudCatalogSettings retains only the Salt stack command runtime settings
// needed until P3-06 moves stack commands onto the unified execution channel.
type CloudCatalogSettings struct {
	SaltAPIKey      string
	SaltLoginKey    string
	SaltMasterAppID string
	SaltScriptRoot  string
	SaltFileRoot    string
	SaltCommands    string
}

// CloudRuntime executes registered Salt stack commands against the configured
// runtime endpoint until P3-06 replaces it.
type CloudRuntime struct {
	endpoint     string
	catalog      CloudCatalogSettings
	saltCommands map[saltCommandKey]saltCommandRegistration
	client       *http.Client
}

func WithCloudRuntime(provider *Provider, endpoint, _ string, catalog ...CloudCatalogSettings) (*Provider, error) {
	var settings CloudCatalogSettings
	if len(catalog) > 0 {
		settings = catalog[0]
	}
	if endpoint == "" && settings == (CloudCatalogSettings{}) {
		return provider, nil
	}
	for _, setting := range []string{settings.SaltAPIKey, settings.SaltLoginKey, settings.SaltMasterAppID, settings.SaltScriptRoot, settings.SaltFileRoot} {
		if len(setting) > 255 || strings.ContainsAny(setting, "\r\n\x00") {
			return nil, errors.New("Salt 执行网关配置无效")
		}
	}
	commands, err := parseSaltCommandRegistry(settings.SaltCommands)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(endpoint)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
		target.Opaque != "" || target.Fragment != "" || target.RawQuery != "" {
		return nil, errors.New("Salt 执行网关需要已配置的 HTTPS 地址")
	}
	out := Provider{}
	if provider != nil {
		out = *provider
	}
	out.cloudRuntime = &CloudRuntime{
		endpoint:     target.String(),
		catalog:      settings,
		saltCommands: commands,
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	return &out, nil
}

// WithStackOpsCommands parses and attaches transitional stack operation command
// registrations without requiring the removed cloud runtime endpoint.
func WithStackOpsCommands(provider *Provider, raw string) (*Provider, error) {
	if strings.TrimSpace(raw) == "" {
		return provider, nil
	}
	commands, err := parseSaltCommandRegistry(raw)
	if err != nil {
		return nil, err
	}
	out := Provider{}
	if provider != nil {
		out = *provider
	}
	if out.cloudRuntime == nil {
		out.cloudRuntime = &CloudRuntime{
			saltCommands: commands,
			client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}},
		}
	} else {
		copied := *out.cloudRuntime
		copied.saltCommands = commands
		out.cloudRuntime = &copied
	}
	return &out, nil
}

func (c *CloudRuntime) saltRequest(ctx context.Context, app, actor string, body document, timeout time.Duration) (document, error) {
	return c.saltOperation(ctx, app, actor, c.catalog.SaltAPIKey, body, timeout)
}

type runtimeOperationRejected string

func (e runtimeOperationRejected) Error() string { return string(e) }

func (c *CloudRuntime) saltOperation(ctx context.Context, app, actor, operation string, body any, timeout time.Duration) (document, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, modelError("执行网关请求格式无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", app)
	if actor != "" {
		req.Header.Set("userid", actor)
	}
	req.Header.Set("appkey", operation)
	client := *c.client
	client.Timeout = timeout
	res, err := client.Do(req)
	if err != nil {
		return nil, modelError("执行网关未确认请求，请查询实际执行状态")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
			return nil, runtimeOperationRejected("执行网关拒绝请求")
		default:
			return nil, modelError("执行网关拒绝请求")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return nil, modelError("执行网关响应无效")
	}
	out, err := decodeDocument(raw)
	if err != nil || out == nil {
		return nil, modelError("执行网关响应无效")
	}
	if code := out.string("code"); code != "" {
		if code != "200" {
			switch code {
			case "201", "400", "401", "403", "422":
				return nil, runtimeOperationRejected("执行网关未接受请求")
			default:
				return nil, modelError("执行网关未接受请求")
			}
		}
		out = objectField(out, "data")
	}
	if out == nil {
		return nil, modelError("执行网关未返回执行数据")
	}
	return out, nil
}

func (c *CloudRuntime) submitSaltPackage(ctx context.Context, hostname, filename, target string) (string, error) {
	data, err := c.saltMasterOperation(ctx, "saltstack", document{"client": "local_async", "fun": "cp.get_file", "type": "saltstack",
		"tgt": []string{hostname}, "arg": []string{"salt://file/" + filename, target}})
	if err != nil {
		return "", err
	}
	return saltAcceptedJob(data, hostname)
}

func saltConfirmedPackageResult(value any, target, filename string) bool {
	text, ok := value.(string)
	return ok && (text == target || text == path.Join(target, filepath.Base(filename)))
}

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
