package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type historicalRuntimeConnection struct {
	Endpoint            string                           `json:"endpoint"`
	SourceApp           string                           `json:"sourceApp"`
	DetailKey           string                           `json:"detailKey"`
	QueryScope          string                           `json:"queryScope"`
	Authorization       string                           `json:"authorization"`
	AuthorizationTenant string                           `json:"authorizationTenant"`
	IAM                 *RuntimeGlobalParameterIAMConfig `json:"iam"`
}

const historicalIDQueryScope = "id"

type historicalRuntimeReader struct {
	connection historicalRuntimeConnection
	binding    string
	client     *http.Client
}

func decodeHistoricalRuntimeConfigs[T any](raw, invalid string) (map[string]T, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errors.New(invalid)
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errors.New(invalid)
	}
	configs := make(map[string]T)
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil {
		return nil, errors.New(invalid)
	}
	return configs, nil
}

func newHistoricalRuntimeReader(environment, kind, providerApp string, config historicalRuntimeConnection, invalid string) (*historicalRuntimeReader, error) {
	endpoint := canonicalHistoricalRuntimeEndpoint(config.Endpoint)
	if endpoint == "" ||
		!validHistoricalEC2ID(environment) || !validHistoricalEC2ID(config.SourceApp) || !validCSBHeader(config.DetailKey) ||
		(config.Authorization != "" && (!validCSBHeader(config.Authorization) || config.IAM != nil)) {
		return nil, errors.New(invalid)
	}
	config.Endpoint = endpoint
	if config.QueryScope == "" {
		config.QueryScope = "metadata"
	}
	if config.QueryScope != "metadata" && config.QueryScope != historicalIDQueryScope {
		return nil, errors.New(invalid)
	}
	identity := []string{"historical-" + kind + "-v2", environment, endpoint, config.SourceApp, config.DetailKey, config.QueryScope}
	if providerApp != "" {
		identity = append(identity, providerApp)
	}
	switch {
	case config.IAM != nil:
		iam := config.IAM
		if !validHistoricalEC2ID(config.AuthorizationTenant) || !validCSBHeader(iam.TokenKey) ||
			!validCSBHeader(iam.Enterprise) || !validCSBHeader(iam.Account) || !validCSBHeader(iam.Secret) ||
			strings.EqualFold(iam.TokenKey, config.DetailKey) {
			return nil, errors.New(invalid)
		}
		identity = append(identity, "iam", config.AuthorizationTenant, iam.TokenKey, iam.Enterprise, iam.Account)
	case config.Authorization != "":
		if config.AuthorizationTenant == "" {
			credential := sha256.Sum256([]byte("historical-" + kind + "-static-credential\x00" + config.Authorization))
			identity = append(identity, "static-credential", hex.EncodeToString(credential[:]))
			break
		}
		if !validHistoricalEC2ID(config.AuthorizationTenant) {
			return nil, errors.New(invalid)
		}
		identity = append(identity, "static", config.AuthorizationTenant)
	default:
		if config.AuthorizationTenant != "" {
			return nil, errors.New(invalid)
		}
		identity = append(identity, "no-authorization")
	}
	scope := sha256.Sum256([]byte(strings.Join(identity, "\x00")))
	return &historicalRuntimeReader{connection: config, binding: hex.EncodeToString(scope[:]), client: &http.Client{
		Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func canonicalHistoricalRuntimeEndpoint(raw string) string {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.Fragment != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Opaque != "" || endpoint.RawPath != "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(endpoint.Hostname(), "."))
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") {
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return ""
		}
		host = addr.String()
	}
	portText := endpoint.Port()
	endpoint.Host = host
	if strings.Contains(host, ":") {
		endpoint.Host = "[" + host + "]"
	}
	if portText != "" {
		port, err := strconv.ParseUint(portText, 10, 16)
		if err != nil || port == 0 {
			return ""
		}
		if port != 443 {
			endpoint.Host = net.JoinHostPort(host, strconv.FormatUint(port, 10))
		}
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	return endpoint.String()
}

func (reader *historicalRuntimeReader) runtimeApplication(ctx context.Context, id, actor, detailApp, iamApp string, body document) (document, document) {
	config := reader.connection
	wire := &RuntimeGlobalParameterProvider{config: RuntimeGlobalParameterConfig{
		Endpoint: config.Endpoint, Method: http.MethodPost, ProviderApp: iamApp, IAM: config.IAM,
	}, client: reader.client}
	auth := config.Authorization
	if config.IAM != nil {
		var ok bool
		auth, ok = wire.confirmedIAMAuthorization(ctx)
		if !ok {
			return nil, nil
		}
	}
	req, err := wire.request(ctx, http.MethodPost, config.DetailKey, actor, auth, body)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("appid", detailApp)
	req.Header.Set("id", id)
	status, data := wire.send(req)
	if status != http.StatusOK || !iacReplyOK(data, true) {
		return nil, nil
	}
	metadata := objectField(data, "metadata")
	if !iacReplyOK(metadata, false) ||
		!iacReplyApplicationMatches(data, detailApp) ||
		!iacReplyApplicationMatches(metadata, detailApp) {
		return nil, nil
	}
	rows := []document{data, metadata}
	if raw, has := data["data"]; has {
		nested, ok := raw.(map[string]any)
		if !ok || !iacReplyOK(nested, false) || !iacReplyApplicationMatches(nested, detailApp) {
			return nil, nil
		}
		rows = append(rows, nested)
	}
	echoed := false
	for i, row := range rows {
		for key, value := range row {
			switch strings.ToLower(key) {
			case "id", "deployid", "jobid":
				if value != id {
					return nil, nil
				}
				if i < 2 {
					echoed = true
				}
			case "list", "items", "results":
				return nil, nil
			}
		}
	}
	if !echoed && config.QueryScope != historicalIDQueryScope {
		return nil, nil
	}
	return data, metadata
}

func iacReplyApplicationMatches(row document, app string) bool {
	for key, given := range row {
		if strings.EqualFold(key, "appId") && given != app {
			return false
		}
	}
	return true
}

func iacReplyOK(row document, topLevel bool) bool {
	if row == nil {
		return false
	}
	for key, flag := range row {
		switch strings.ToLower(key) {
		case "code":
			if value := row.string(key); value != "200" && value != "0000" {
				return false
			}
		case "error", "errors", "iserror", "haserror":
			if !iacReplyEmptyError(flag) {
				return false
			}
		case "errorcode":
			if value := row.string(key); value != "200" && value != "0000" && !iacReplyEmptyError(flag) {
				return false
			}
		case "success", "ok":
			if _, resources := flag.(map[string]any); resources && strings.EqualFold(key, "success") {
				continue
			}
			if !strings.EqualFold(row.string(key), "true") {
				return false
			}
		case "status":
			// In the root envelope this describes the query. In metadata
			// it is the original deployment phase handled by detail.
			if topLevel {
				switch strings.ToLower(row.string(key)) {
				case "200", "0000", "0", "ok", "success", "succeeded", "running", "pending":
				default:
					return false
				}
			}
		}
	}
	return true
}

func iacReplyEmptyError(flag any) bool {
	switch value := flag.(type) {
	case nil:
		return true
	case bool:
		return !value
	case string:
		return value == "" || value == "0"
	case json.Number:
		return value == "0"
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	}
	return false
}

func iacResourceCount(input any) int64 {
	var raw string
	switch value := input.(type) {
	case nil:
		// Java DataUtil.toInt defaults an omitted count to zero.
		return 0
	case json.Number:
		raw = string(value)
	case string:
		raw = value
	default:
		return -1
	}
	count, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || count < 0 {
		return -1
	}
	return count
}

func (p *RuntimeGlobalParameterProvider) confirmedIAMAuthorization(ctx context.Context) (string, bool) {
	status, reply := p.iamTokenResponse(ctx)
	token, _ := reply["access_token"].(string)
	return token, status == http.StatusOK && validCSBHeader(token) && iacReplyOK(reply, true) && iacReplyApplicationMatches(reply, p.config.ProviderApp)
}
