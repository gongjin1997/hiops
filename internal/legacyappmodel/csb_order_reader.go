package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const csbReplyLimit = 1 << 20

type csbOrderConnection struct {
	Endpoint    string                           `json:"endpoint"`
	Method      string                           `json:"method"`
	SourceApp   string                           `json:"sourceApp"`
	ProviderApp string                           `json:"providerApp"`
	DetailKey   string                           `json:"detailKey"`
	SaveKey     string                           `json:"saveKey,omitempty"`
	ExecuteKey  string                           `json:"executeKey,omitempty"`
	Token       string                           `json:"token"`
	Reports     map[string]csbReportRegistration `json:"reports,omitempty"`
}

// Historical orders use only the detail operation. A new Go order also
// requires an explicit pair of save and execute operations for its environment.
type CSBOrderReader struct {
	connection csbOrderConnection
	scope      string
	writeScope string
	site       string
	client     *http.Client
	reports    map[string]*csbReportTarget
}

func DecodeCSBOrderReaders(raw string) (map[string]*CSBOrderReader, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	const message = "应用订购 V1 的 CSB 环境配置无效"
	if _, err := decodeESImportObject([]byte(raw)); len(raw) > 1<<20 || err != nil {
		return nil, errors.New(message)
	}
	configs := make(map[string]csbOrderConnection)
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil || configs == nil || len(configs) > 256 || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New(message)
	}
	readers := make(map[string]*CSBOrderReader, len(configs))
	for environment, cfg := range configs {
		endpoint, err := url.Parse(cfg.Endpoint)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
			endpoint.Fragment != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Opaque != "" ||
			!validHistoricalEC2ID(environment) || !validHistoricalEC2ID(cfg.SourceApp) || !validHistoricalEC2ID(cfg.ProviderApp) ||
			!validCSBHeader(cfg.DetailKey) || !validCSBHeader(cfg.Token) {
			return nil, errors.New(message)
		}
		if cfg.Method == "" {
			cfg.Method = http.MethodPost
		}
		if cfg.Method != http.MethodPost && cfg.Method != http.MethodGet {
			return nil, errors.New(message)
		}
		scope := csbReadScope(environment, cfg.SourceApp, cfg.ProviderApp, cfg.Method, endpoint.String())
		writeScope := ""
		if cfg.SaveKey != "" || cfg.ExecuteKey != "" {
			if cfg.Method != http.MethodPost || !validCSBHeader(cfg.SaveKey) || !validCSBHeader(cfg.ExecuteKey) ||
				cfg.SaveKey == cfg.ExecuteKey || cfg.ExecuteKey == cfg.DetailKey || cfg.SaveKey == cfg.DetailKey {
				return nil, errors.New(message)
			}
			writeScope = csbStackHash(strings.Join([]string{"csb-order-write-v1", scope, cfg.SaveKey, cfg.ExecuteKey, cfg.DetailKey}, "\x00"))
		}
		reports, err := csbReportTargets(environment, cfg, csbSite(endpoint))
		if err != nil {
			return nil, err
		}
		readers[environment] = &CSBOrderReader{
			connection: cfg,
			scope:      scope,
			writeScope: writeScope,
			site:       csbSite(endpoint),
			reports:    reports,
			client:     &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		}
	}
	return readers, nil
}

func csbReadScope(environment, sourceApp, providerApp, method, endpoint string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{environment, sourceApp, providerApp, method, endpoint}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func csbSite(endpoint *url.URL) string {
	site := *endpoint
	host := strings.TrimSuffix(strings.ToLower(site.Hostname()), ".")
	switch port := site.Port(); {
	case port != "" && port != "443":
		site.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		site.Host = "[" + host + "]"
	default:
		site.Host = host
	}
	if site.Path == "" {
		site.Path = "/"
	}
	return site.String()
}

func validCSBHeader(value string) bool {
	if len(value) == 0 || len(value) > 4096 || strings.TrimSpace(value) != value {
		return false
	}
	for _, c := range value {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}

func (p *Provider) WithCSBOrderReader(reader *CSBOrderReader) *Provider {
	if p == nil && reader == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.csbOrderRead = reader
	return &scoped
}

func (p *Provider) csbReader() *CSBOrderReader {
	if p == nil {
		return nil
	}
	return p.csbOrderRead
}

// Original CSB JSON fields are sometimes serialized a second time by Runtime.
func csbObject(value any) document {
	switch data := value.(type) {
	case map[string]any:
		return data
	case string:
		doc, _ := decodeESImportObject([]byte(data))
		return doc
	default:
		return nil
	}
}

func csbAcceptedOrder(value any) string {
	data := csbObject(value)
	if _, wrapped := data["data"]; wrapped {
		if _, ambiguous := data["success"]; ambiguous {
			return ""
		}
		data = csbObject(data["data"])
	}
	accepted, ok := data["success"].(bool)
	id := data.string("result")
	if !ok || !accepted || !validHistoricalEC2ID(id) {
		return ""
	}
	return id
}

type csbOrderResult struct {
	status  string
	outputs int
	hosts   []resourceAgentNode
}

func (reader *CSBOrderReader) request(ctx context.Context, method, key, id string, payload []byte) document {
	cfg := reader.connection
	var body io.Reader
	if method == http.MethodPost {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.Endpoint, body)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("appKey", key)
	req.Header.Set("appid", cfg.ProviderApp)
	req.Header.Set("csb-token", cfg.Token)
	if id != "" {
		req.Header.Set("id", id)
	}
	res, err := reader.client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, csbReplyLimit+1))
	if err != nil || len(raw) > csbReplyLimit {
		return nil
	}
	// The old HTTP helper added its own code/data envelope. The actual
	// Runtime wire body is the operation result inside that envelope.
	data, err := decodeESImportObject(raw)
	if err != nil {
		return nil
	}
	return data
}

func (reader *CSBOrderReader) detail(ctx context.Context, id string) csbOrderResult {
	unknown := csbOrderResult{status: "unconfirmed"}
	data := reader.request(ctx, reader.connection.Method, reader.connection.DetailKey, id, []byte("{}"))
	if !csbEchoesOrder(data, id) {
		return unknown
	}
	success, ok := data["success"].(bool)
	if !ok {
		return unknown
	}
	if !success {
		return csbOrderResult{status: "rejected"}
	}
	result := csbObject(data["result"])
	switch result.string("status") {
	case "doing":
		return csbOrderResult{status: "doing"}
	case "complete":
		content := csbObject(result["content"])
		outputs := csbObject(content["outputs"])
		if result["content"] != nil && content == nil || content["outputs"] != nil && outputs == nil {
			return unknown
		}
		for _, item := range outputs {
			if csbObject(item) == nil {
				return unknown
			}
		}
		// Historical orders consume only the count. A native order separately
		// validates the entire host set against its requested count.
		return csbOrderResult{status: "complete", outputs: len(outputs), hosts: csbNodeOutputs(id, outputs)}
	case "fail", "failed", "error":
		return csbOrderResult{status: "rejected"}
	default:
		return unknown
	}
}
