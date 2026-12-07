package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// MasterReportInput names a registered target and its approved script text.
type MasterReportInput struct {
	MasterIP   string `json:"masterIp"`
	E4XIP      string `json:"e4xIp"`
	Enterprise string `json:"enterprise"`
	Script     string `json:"script"`
}

type MasterReportProviderConfig struct {
	Endpoint         string              `json:"endpoint"`
	LocalApp         string              `json:"localApp"`
	SaveKey          string              `json:"saveKey"`
	QueryKey         string              `json:"queryKey"`
	MasterAPIPattern string              `json:"masterApiPattern"`
	Targets          []MasterReportInput `json:"targets"`
}

type MasterReportOutcome string

const (
	MasterReportSaved    MasterReportOutcome = "saved"
	MasterReportReady    MasterReportOutcome = "ready"
	MasterReportWaiting  MasterReportOutcome = "waiting"
	MasterReportRejected MasterReportOutcome = "rejected"
	MasterReportUnknown  MasterReportOutcome = "unknown"
	MasterReportNotSent  MasterReportOutcome = "not-sent"
)

type MasterReportProvider struct {
	environment, app, endpoint, saveKey, queryKey, binding string
	targets                                                map[string]masterReportTarget
	client                                                 *http.Client
}

type masterReportTarget struct {
	MasterReportInput
	masterAPI, sendFileURL string
}

var (
	errMasterReportRegistration = errors.New("主节点上报环境登记无效")
	errMasterReportTarget       = modelError("主节点上报目标或配置与当前环境登记不匹配")
	masterReportEnterprise      = regexp.MustCompile(`^[a-zA-Z0-9._-]{32}$`)
)

func DecodeMasterReportProviders(raw string) (map[string]*MasterReportProvider, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 1<<20 {
		return nil, errMasterReportRegistration
	}
	if _, err := decodeESImportObject([]byte(raw)); err != nil {
		return nil, errMasterReportRegistration
	}
	var configs map[string]MasterReportProviderConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil || configs == nil {
		return nil, errMasterReportRegistration
	}
	providers := make(map[string]*MasterReportProvider, len(configs))
	for project, config := range configs {
		reg, err := NewMasterReportProvider(project, config, nil)
		if err != nil {
			return nil, err
		}
		providers[project] = reg
	}
	return providers, nil
}

func NewMasterReportProvider(environment string, cfg MasterReportProviderConfig, transport http.RoundTripper) (*MasterReportProvider, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Opaque != "" ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || !validHistoricalEC2ID(environment) || !validHistoricalEC2ID(cfg.LocalApp) ||
		!validCSBHeader(cfg.SaveKey) || !validCSBHeader(cfg.QueryKey) || strings.EqualFold(cfg.SaveKey, cfg.QueryKey) ||
		len(cfg.Targets) == 0 || len(cfg.Targets) > 100 {
		return nil, errMasterReportRegistration
	}
	if cfg.MasterAPIPattern != "" {
		if err := validateResourceMasterSettings(CloudCatalogSettings{MasterSaveKey: cfg.SaveKey, MasterQueryKey: cfg.QueryKey, MasterAPIPattern: cfg.MasterAPIPattern}); err != nil {
			return nil, errMasterReportRegistration
		}
	}
	p := &MasterReportProvider{environment: environment, app: cfg.LocalApp, endpoint: endpoint.String(), saveKey: cfg.SaveKey, queryKey: cfg.QueryKey,
		targets: make(map[string]masterReportTarget, len(cfg.Targets)), client: &http.Client{Transport: transport, Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	identities := make([]string, 0, len(cfg.Targets))
	for _, in := range cfg.Targets {
		if !masterReportIPv4(in.MasterIP) || !masterReportIPv4(in.E4XIP) || !masterReportEnterprise.MatchString(in.Enterprise) ||
			strings.TrimSpace(in.Script) == "" || len(utf16.Encode([]rune(in.Script))) > 5000 || strings.ContainsRune(in.Script, 0) ||
			p.targets[in.MasterIP].MasterIP != "" {
			return nil, errMasterReportRegistration
		}
		target := masterReportTarget{MasterReportInput: in}
		if in.MasterIP == in.E4XIP {
			target.masterAPI = "http://" + in.E4XIP + ":8000"
			target.sendFileURL = "http://" + in.E4XIP + ":10064/liveops/opsFile/api/fileManager/upLoadFile"
		} else {
			if cfg.MasterAPIPattern == "" {
				return nil, errMasterReportRegistration
			}
			target.masterAPI = strings.Replace(cfg.MasterAPIPattern, "e4xip", in.E4XIP, 1)
		}
		p.targets[in.MasterIP] = target
		identity, _ := json.Marshal([]string{in.MasterIP, in.E4XIP, in.Enterprise, in.Script, target.masterAPI, target.sendFileURL})
		digest := sha256.Sum256(identity)
		identities = append(identities, hex.EncodeToString(digest[:]))
	}
	slices.Sort(identities)
	parts := append([]string{"appdeploy-master-report-v1", p.environment, p.app, p.endpoint, p.saveKey, p.queryKey}, identities...)
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	p.binding = hex.EncodeToString(digest[:])
	return p, nil
}

func masterReportIPv4(raw string) bool {
	ip, err := netip.ParseAddr(raw)
	return err == nil && ip.Is4() && ip.String() == raw && ip.As4()[0] != 0
}

func (p *Provider) WithMasterReportProvider(reg *MasterReportProvider) *Provider {
	if p == nil && reg == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.masterReport = reg
	return &scoped
}

func (p *Provider) MasterReportBinding(app string) string {
	if p == nil || p.masterReport == nil || p.masterReport.app != app {
		return ""
	}
	return p.masterReport.binding
}

func (p *Provider) PrepareMasterReport(app, binding string, in MasterReportInput) error {
	_, err := p.masterReportTarget(app, binding, in)
	return err
}

func (p *Provider) masterReportTarget(app, binding string, in MasterReportInput) (masterReportTarget, error) {
	if binding == "" || p.MasterReportBinding(app) != binding {
		return masterReportTarget{}, errMasterReportTarget
	}
	registered := p.masterReport.targets[in.MasterIP]
	if registered.MasterIP == "" || registered.E4XIP != in.E4XIP || registered.Enterprise != in.Enterprise ||
		registered.Script != in.Script {
		return masterReportTarget{}, errMasterReportTarget
	}
	return registered, nil
}

func (p *Provider) SaveMasterReport(ctx context.Context, app, binding, actor string, in MasterReportInput,
	beforeWrite func(context.Context) (bool, error)) (MasterReportOutcome, error) {
	target, err := p.masterReportTarget(app, binding, in)
	if err != nil || !validCSBHeader(actor) || beforeWrite == nil {
		return MasterReportNotSent, errMasterReportTarget
	}
	body := document{"userid": actor, "masterIp": target.MasterIP, "masterApi": target.masterAPI, "enterprise": target.Enterprise,
		"status": "ok", "minionScript": target.Script}
	if target.sendFileURL != "" {
		body["sendFileUrl"] = target.sendFileURL
	}
	req, err := p.masterReport.request(ctx, p.masterReport.saveKey, actor, body)
	if err != nil || ctx.Err() != nil {
		return MasterReportNotSent, err
	}
	if allowed, err := beforeWrite(ctx); err != nil || !allowed {
		return MasterReportNotSent, err
	}
	disposition, row := p.masterReport.send(req)
	if disposition != "" {
		return disposition, nil
	}
	switch row.string("code") {
	case "200":
		return MasterReportSaved, nil
	case "201", "400", "401", "403", "404", "405", "422":
		return MasterReportRejected, nil
	default:
		return MasterReportUnknown, nil
	}
}

func (p *Provider) CheckMasterReport(ctx context.Context, app, binding, actor string, in MasterReportInput,
	saveAcknowledged bool) (MasterReportOutcome, error) {
	target, err := p.masterReportTarget(app, binding, in)
	if err != nil || !validCSBHeader(actor) {
		return MasterReportNotSent, errMasterReportTarget
	}
	req, err := p.masterReport.request(ctx, p.masterReport.queryKey, actor, document{"masterIp": target.MasterIP})
	if err != nil {
		return MasterReportNotSent, err
	}
	disposition, reply := p.masterReport.send(req)
	if disposition != "" {
		return disposition, nil
	}
	if code := reply.string("code"); code != "" && code != "200" {
		return MasterReportUnknown, nil
	}
	if value, exists := reply["list"]; exists {
		if status := reply.string("status"); status != "" && status != "0000" && status != "200" {
			return MasterReportUnknown, nil
		}
		rows, ok := value.([]any)
		if !ok {
			return MasterReportUnknown, nil
		}
		if len(rows) == 0 {
			return MasterReportWaiting, nil
		}
		if len(rows) != 1 {
			return MasterReportUnknown, nil
		}
		reply, _ = rows[0].(map[string]any)
	}
	if reply.string("masterIp") != target.MasterIP {
		return MasterReportUnknown, nil
	}
	sendFileURL := target.sendFileURL
	if sendFileURL == "" {
		// The original system service derives this when the request omits it.
		sendFileURL = target.masterAPI + "/liveops/opsFile/api/fileManager/upLoadFile"
	}
	for key, expected := range map[string]string{"appid": app, "appId": app, "enterprise": target.Enterprise, "masterApi": target.masterAPI,
		"minionScript": target.Script, "sendFileUrl": sendFileURL} {
		given, present := reply[key]
		if present && given != expected {
			return MasterReportUnknown, nil
		}
		if !saveAcknowledged && (key == "enterprise" || key == "masterApi" || key == "minionScript" || key == "sendFileUrl" && target.sendFileURL != "") && !present {
			return MasterReportUnknown, nil
		}
	}
	status, ok := reply["runningStatus"].(string)
	if !ok || status == "" {
		return MasterReportUnknown, nil
	}
	if strings.ReplaceAll(status, " ", "") != "ok" {
		return MasterReportWaiting, nil
	}
	// The list envelope and the directory row carry separate statuses.
	if registrationStatus, present := reply["status"]; present && registrationStatus != "ok" && registrationStatus != "success" {
		return MasterReportUnknown, nil
	}
	return MasterReportReady, nil
}

func (p *MasterReportProvider) request(ctx context.Context, key, actor string, body document) (*http.Request, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, modelError("无法准备主节点登记请求")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, modelError("无法准备主节点登记请求")
	}
	r.GetBody = nil
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("appid", p.app)
	r.Header.Set("userid", actor)
	r.Header.Set("appKey", key)
	return r, nil
}

func (p *MasterReportProvider) send(req *http.Request) (MasterReportOutcome, document) {
	res, err := p.client.Do(req)
	if err != nil {
		return MasterReportUnknown, nil
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return MasterReportRejected, nil
	case http.StatusOK:
	default:
		return MasterReportUnknown, nil
	}
	const maxMasterReportReceipt = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxMasterReportReceipt+1))
	if err != nil || len(raw) > maxMasterReportReceipt {
		return MasterReportUnknown, nil
	}
	row, err := decodeESImportObject(raw)
	if err != nil {
		return MasterReportUnknown, nil
	}
	return "", row
}
