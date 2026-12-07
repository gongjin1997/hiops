package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Only the system-owned registration chooses these values. Neither model input
// nor an observed cluster may choose its own URL, credentials or operation key.
type eksRuntimeRegistration struct {
	Environment, LocalApp, Endpoint, Authorization, CreateKey, QueryKey, Method, CAPEM string
	Tenants                                                                            []eksRuntimeTenant
}

type eksRuntimeSite struct {
	app, endpoint, authorization, createKey, queryKey, method, binding string
	tenants                                                            map[eksRuntimeTenant]bool
	client                                                             *http.Client
}

func newEKSRuntimeSite(c eksRuntimeRegistration) (*eksRuntimeSite, error) {
	bad := modelError("建群网关的环境、固定端点或账号登记无效")
	target, err := url.Parse(c.Endpoint)
	if err != nil || len(c.Endpoint) > 2048 || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Opaque != "" || target.RawQuery != "" || target.ForceQuery || strings.Contains(c.Endpoint, "#") || strings.ContainsFunc(target.Path, unicode.IsControl) ||
		!validECRID(c.Environment) || !validECRID(c.LocalApp) || !validCSBHeader(c.Authorization) || !validCSBHeader(c.CreateKey) || !validCSBHeader(c.QueryKey) || c.CreateKey == c.QueryKey || len(c.Tenants) == 0 || len(c.Tenants) > 256 {
		return nil, bad
	}
	if port := target.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return nil, bad
		}
	}
	method := strings.ToUpper(c.Method)
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodPut {
		return nil, bad
	}
	tenants := make(map[eksRuntimeTenant]bool, len(c.Tenants))
	for _, h := range c.Tenants {
		if !h.valid() || tenants[h] {
			return nil, bad
		}
		tenants[h] = true
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAPEM != "" {
		tlsCfg.RootCAs = x509.NewCertPool()
		if len(c.CAPEM) > 1<<16 || !tlsCfg.RootCAs.AppendCertsFromPEM([]byte(c.CAPEM)) {
			return nil, bad
		}
	}
	const timeout = 12 * time.Second
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSClientConfig: tlsCfg, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16 << 10, DisableKeepAlives: true, DisableCompression: true,
	}}
	return &eksRuntimeSite{app: c.LocalApp, endpoint: target.String(), authorization: c.Authorization, createKey: c.CreateKey, queryKey: c.QueryKey, method: method, tenants: tenants, client: client,
		binding: resourceNetworkID("eks-gateway-v1", c.Environment, c.LocalApp, csbSite(target), method, c.CreateKey, c.QueryKey)}, nil
}

func (s *eksRuntimeSite) allowed(p EKSPlan, actor, attempt string) bool {
	if s == nil || !validCSBHeader(actor) || !validXACAttempt(attempt) || !s.tenants[p.runtimeTenant()] {
		return false
	}
	name := p["clusterName"]
	return strings.TrimSpace(name) == name && name != "" && validECRText(name, 1024, false)
}
func (s *eksRuntimeSite) privateRemote(id string) bool {
	for _, v := range []string{s.authorization, strings.TrimPrefix(s.authorization, "Bearer "), s.createKey, s.queryKey} {
		if id == v || len(v) >= 6 && strings.Contains(id, v) {
			return true
		}
	}
	return false
}

func (s *eksRuntimeSite) request(ctx context.Context, p EKSPlan, actor, attempt string, create bool) (*http.Request, error) {
	if !s.allowed(p, actor, attempt) {
		return nil, modelError("建群计划与当前环境或登记云账号不符")
	}
	body := []byte("{}")
	key := s.queryKey
	if create {
		var err error
		body, err = json.Marshal(p.runtimeBody())
		if err != nil || len(body) > maxCSBStackBody {
			return nil, modelError("建群请求体无效")
		}
		key = s.createKey
	}
	req, err := http.NewRequestWithContext(ctx, s.method, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, modelError("建群请求无法构造")
	}
	req.GetBody = nil
	h, _ := json.Marshal(p.runtimeTenant().hic(true))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", s.app)
	req.Header.Set("userid", actor)
	req.Header.Set("authorization", s.authorization)
	req.Header.Set("appKey", key)
	req.Header.Set("X-HIC-Info", string(h))
	if create {
		req.Header.Set(xacRequestIDHeader, attempt)
	}
	return req, nil
}
func (s *eksRuntimeSite) exchange(req *http.Request) ([]byte, int) {
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCSBStackBody+1))
	if err != nil || len(raw) > maxCSBStackBody || !utf8.Valid(raw) {
		return nil, 0
	}
	return raw, resp.StatusCode
}

// An explicit refusal with no payload ends the local operation. A contradictory
// or unreadable response cannot establish the disposition of a submitted write.
func eksDefiniteRefusal(raw []byte, status int) bool {
	if csbStackHTTPRejection(status) {
		return true
	}
	if status != http.StatusOK {
		return false
	}
	obj, ok := ecrObject(raw)
	if !ok {
		return false
	}
	data, exists := obj["data"]
	if exists && !bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return false
	}
	if code, present := obj["code"]; present {
		value, scalar := ecrScalar(code)
		if scalar && value != "200" {
			n, err := strconv.Atoi(value)
			return value == "201" || err == nil && csbStackHTTPRejection(n)
		}
	}
	return ecrEnvelopeOutcome(obj, false) == CSBStackRejected
}

func (s *eksRuntimeSite) readList(ctx context.Context, p EKSPlan, actor, attempt string) (eksRuntimeClusterList, CSBStackOutcome) {
	req, err := s.request(ctx, p, actor, attempt, false)
	if err != nil {
		return eksRuntimeClusterList{}, CSBStackNotSent
	}
	raw, status := s.exchange(req)
	if eksDefiniteRefusal(raw, status) {
		return eksRuntimeClusterList{}, CSBStackRejected
	}
	if status != http.StatusOK {
		return eksRuntimeClusterList{}, CSBStackUnknown
	}
	list, ok := decodeEKSClusterList(raw, p.runtimeTenant())
	if !ok {
		return eksRuntimeClusterList{}, CSBStackUnknown
	}
	return list, ""
}

// The modifying request has a single dispatch point. The callback reserves
// the physical tenant/name and persists the attempt before the network write.
// A confirmed prior same-name cluster must never be treated as this creation.
func (s *eksRuntimeSite) submit(ctx context.Context, p EKSPlan, actor, attempt string, before func(context.Context) (bool, error)) (eksRuntimeAck, CSBStackOutcome, error) {
	if !s.allowed(p, actor, attempt) || before == nil {
		return eksRuntimeAck{}, CSBStackNotSent, modelError("建群申请缺少已登记环境、申请人或派发记录")
	}
	list, outcome := s.readList(ctx, p, actor, attempt)
	if outcome == CSBStackRejected {
		return eksRuntimeAck{}, outcome, modelError("集群站点拒绝读取清单")
	}
	if outcome != "" {
		return eksRuntimeAck{}, CSBStackNotSent, modelError("未取得完整的集群清单")
	}
	if _, already, _ := list.unique(p["clusterName"]); already {
		return eksRuntimeAck{}, CSBStackRejected, modelError("登记范围已存在同名集群")
	}
	req, err := s.request(ctx, p, actor, attempt, true)
	if err != nil {
		return eksRuntimeAck{}, CSBStackNotSent, err
	}
	if err = ctx.Err(); err != nil {
		return eksRuntimeAck{}, CSBStackNotSent, err
	}
	grant, err := before(ctx)
	if err != nil || !grant {
		return eksRuntimeAck{}, CSBStackNotSent, err
	}
	ack := eksRuntimeAck{Binding: s.attemptBinding(p, actor, attempt)}
	raw, status := s.exchange(req)
	if eksDefiniteRefusal(raw, status) {
		return ack, CSBStackRejected, nil
	}
	if status != http.StatusOK {
		return ack, CSBStackUnknown, nil
	}
	data, ok := eksResponsePayload(raw)
	if !ok {
		return ack, CSBStackUnknown, nil
	}
	row, ok := ecrObject(data)
	if !ok {
		return ack, CSBStackUnknown, nil
	}
	attrs := row
	if nested, has := row["attributes"]; has {
		attrs, ok = ecrObject(nested)
		if !ok {
			return ack, CSBStackUnknown, nil
		}
	}
	if !eksEnvelopeOK(row) || !eksEnvelopeOK(attrs) || !eksTenantMatches(row, attrs, p.runtimeTenant()) {
		return ack, CSBStackUnknown, nil
	}
	echo, ok := eksRequestEcho(row, attrs)
	if !ok || echo != "" && echo != attempt {
		return ack, CSBStackUnknown, nil
	}
	if name, ok := eksOptionalScalar(attrs, "clusterName"); !ok || name != "" && name != p["clusterName"] {
		return ack, CSBStackUnknown, nil
	}
	id, ok := eksOptionalScalar(attrs, "clusterId")
	if !ok || id != "" && (!validECRID(id) || id == attempt || s.privateRemote(id)) {
		return ack, CSBStackUnknown, nil
	}
	ack.Acknowledged, ack.ExpectedID = true, id
	return ack, CSBStackAccepted, nil
}
func (s *eksRuntimeSite) observe(ctx context.Context, p EKSPlan, actor, attempt string, ack eksRuntimeAck) CSBStackReceipt {
	if !s.allowed(p, actor, attempt) || ack.Binding == "" || ack.Binding != s.attemptBinding(p, actor, attempt) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}
	}
	list, outcome := s.readList(ctx, p, actor, attempt)
	if outcome != "" {
		return CSBStackReceipt{Outcome: outcome}
	}
	return s.evaluate(list, p, actor, attempt, ack)
}
