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
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Endpoint includes the cloud tenant, for example https://heat.example/v1/tenant.
// The address, credential and optional network mappings come from the environment.
type ECSHeatConfig struct {
	Endpoint  string `json:"endpoint"`
	Token     string `json:"token"`
	CAPEM     string `json:"caPEM,omitempty"`
	NetworkID string `json:"networkId,omitempty"`
	SubnetID  string `json:"subnetId,omitempty"`
}
type ecsHeatSite struct {
	site                             *ecsRegisteredSite
	endpoint, token, network, subnet string
	client                           *http.Client
}

var ecsHeatStackName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]*$`)

func newECSHeatSite(site *ecsRegisteredSite, c ECSHeatConfig) (ecsSiteBackend, string, string, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || len(c.Endpoint) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || strings.Contains(c.Endpoint, "#") || !validCSBHeader(c.Token) {
		return nil, "", "", errECSRegistration
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	segments := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(segments) < 2 || segments[len(segments)-2] != "v1" || path.Clean(u.Path) != u.Path || !validECRID(segments[len(segments)-1]) {
		return nil, "", "", errECSRegistration
	}
	if c.NetworkID == "" {
		c.NetworkID = site.config.VPC
	}
	if c.SubnetID == "" {
		c.SubnetID = site.config.Subnet
	}
	if !validECRID(c.NetworkID) || !validECRID(c.SubnetID) {
		return nil, "", "", errECSRegistration
	}
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAPEM != "" {
		conf.RootCAs = x509.NewCertPool()
		if len(c.CAPEM) > 1<<16 || !conf.RootCAs.AppendCertsFromPEM([]byte(c.CAPEM)) {
			return nil, "", "", errECSRegistration
		}
	}
	const timeout = 12 * time.Second
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{TLSClientConfig: conf, DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16 << 10, DisableCompression: true, DisableKeepAlives: true}}
	prepared := &ecsHeatSite{site: site, endpoint: u.String(), token: c.Token, network: c.NetworkID, subnet: c.SubnetID, client: client}
	physical := resourceNetworkID("openstack-heat-ecs-v1", csbSite(u))
	return prepared, resourceNetworkID("ecs-heat-site-v1", physical, c.NetworkID, c.SubnetID), physical, nil
}

// The template never embeds a password. Heat receives its value as a hidden
// parameter in the creation request. Only the registered cloud-init is used.
func (h *ecsHeatSite) template(p ECSPlan) document {
	resources := document{}
	hosts := []any{}
	for i, host := range p.hostNames() {
		server := "server_" + strconv.Itoa(i)
		rootName := "root_" + strconv.Itoa(i)
		resources[rootName] = document{"type": "OS::Cinder::Volume", "properties": document{"name": host + "-root", "image": p.ImageRef, "volume_type": p.RootType, "size": p.RootSize, "availability_zone": p.AZ}}
		mappings := []any{document{"volume_id": document{"get_resource": rootName}, "boot_index": 0, "delete_on_termination": false}}
		if p.DataType != "" && p.DataSize != nil && *p.DataSize > 0 {
			volume := "data_" + strconv.Itoa(i)
			resources[volume] = document{"type": "OS::Cinder::Volume", "properties": document{"name": host + "-data", "availability_zone": p.AZ, "size": *p.DataSize, "volume_type": p.DataType}}
			mappings = append(mappings, document{"volume_id": document{"get_resource": volume}, "boot_index": -1, "delete_on_termination": false})
		}
		props := document{"name": host, "availability_zone": p.AZ, "flavor": p.Flavor, "admin_pass": document{"get_param": "admin_password"}, "block_device_mapping_v2": mappings,
			"networks": []any{document{"network": h.network, "subnet": h.subnet}}}
		if h.site.config.CloudInit != "" {
			props["user_data_format"] = "RAW"
			props["user_data"] = h.site.config.CloudInit
		}
		resources[server] = document{"type": "OS::Nova::Server", "properties": props}
		hosts = append(hosts, document{"id": document{"get_resource": server}, "hostName": document{"get_attr": []string{server, "show", "name"}}, "ip": document{"get_attr": []string{server, "first_address"}}})
	}
	return document{"heat_template_version": "2021-04-16", "parameters": document{"admin_password": document{"type": "string", "hidden": true}}, "resources": resources, "outputs": document{"hosts": document{"value": hosts}}}
}
func (h *ecsHeatSite) tags(p ECSPlan, actor, attempt string) []string {
	template := xacOutputDigest(h.template(p))
	return []string{"liveops-attempt-" + attempt, "liveops-plan-" + resourceNetworkID(h.site.binding, actor, p.SourceName, template)}
}

func (h *ecsHeatSite) exchange(ctx context.Context, method, target string, payload []byte) (map[string]json.RawMessage, int) {
	request, err := http.NewRequestWithContext(ctx, method, h.endpoint+target, bytes.NewReader(payload))
	if err != nil {
		return nil, 0
	}
	request.GetBody = nil
	request.Header.Set("X-Auth-Token", h.token)
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	reply, err := h.client.Do(request)
	if err != nil {
		return nil, 0
	}
	defer reply.Body.Close()
	if reply.StatusCode < 200 || reply.StatusCode >= 300 {
		return nil, reply.StatusCode
	}
	raw, err := io.ReadAll(io.LimitReader(reply.Body, maxCSBStackBody+1))
	if err != nil || len(raw) > maxCSBStackBody || !utf8.Valid(raw) {
		return nil, 0
	}
	row, ok := ecrObject(raw)
	if !ok {
		return nil, 0
	}
	return row, reply.StatusCode
}
func (h *ecsHeatSite) submit(ctx context.Context, p ECSPlan, actor, attempt string, before func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	if !validXACAttempt(attempt) || !validCSBHeader(actor) || !ecsHeatStackName.MatchString(p.SourceName) || len(p.SourceName) > 255 || before == nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errECSRegistration
	}
	body, err := json.Marshal(document{"stack_name": p.SourceName, "template": h.template(p), "parameters": document{"admin_password": p.AdminPass}, "tags": strings.Join(h.tags(p, actor, attempt), ","), "disable_rollback": false})
	if err != nil || len(body) > maxCSBStackBody {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errECSRegistration
	}
	if err = ctx.Err(); err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	ok, err := before(ctx)
	if !ok || err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	row, status := h.exchange(ctx, http.MethodPost, "/stacks", body)
	if status == http.StatusConflict || csbStackHTTPRejection(status) {
		return CSBStackReceipt{Outcome: CSBStackRejected}, nil
	}
	stack, ok := ecrObject(row["stack"])
	id := ecrAttribute(stack, "id")
	if status != http.StatusCreated || !ok || !componentUID.MatchString(id) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
}
func (h *ecsHeatSite) match(row map[string]json.RawMessage, p ECSPlan, actor, attempt, id string) bool {
	if !componentUID.MatchString(id) || ecrAttribute(row, "id") != id || ecrAttribute(row, "stack_name") != p.SourceName {
		return false
	}
	tags := []string{}
	if json.Unmarshal(row["tags"], &tags) != nil {
		return false
	}
	have := make(map[string]bool, len(tags))
	for _, t := range tags {
		have[t] = true
	}
	for _, tag := range h.tags(p, actor, attempt) {
		if !have[tag] {
			return false
		}
	}
	return true
}
func (h *ecsHeatSite) lookup(ctx context.Context, p ECSPlan, actor, attempt string) (string, bool) {
	// Search by the registered physical name. Only the response may supply
	// the attempt tag, plan tag and generated UUID.
	row, status := h.exchange(ctx, http.MethodGet, "/stacks?"+url.Values{"name": {p.SourceName}, "limit": {"2"}}.Encode(), nil)
	var rows []json.RawMessage
	if status != http.StatusOK || json.Unmarshal(row["stacks"], &rows) != nil || len(rows) != 1 {
		return "", false
	}
	candidate, ok := ecrObject(rows[0])
	if !ok {
		return "", false
	}
	if ecrAttribute(candidate, "stack_name") != p.SourceName {
		return "", false
	}
	id := ecrAttribute(candidate, "id")
	// Some Heat versions omit tags in list summaries. The named detail below
	// must independently confirm both tags before binding this ID.
	return id, componentUID.MatchString(id)
}
func (h *ecsHeatSite) read(ctx context.Context, p ECSPlan, actor, attempt, id string) (map[string]json.RawMessage, int) {
	row, status := h.exchange(ctx, http.MethodGet, "/stacks/"+url.PathEscape(p.SourceName)+"/"+url.PathEscape(id), nil)
	if status != http.StatusOK {
		return nil, status
	}
	stack, ok := ecrObject(row["stack"])
	if !ok || !h.match(stack, p, actor, attempt, id) {
		return nil, 0
	}
	return stack, status
}
func (h *ecsHeatSite) observe(ctx context.Context, p ECSPlan, actor, attempt, id string) (CSBStackReceipt, []ECSHost, error) {
	uncertain := CSBStackReceipt{Outcome: CSBStackUnknown, ID: id}
	if !validXACAttempt(attempt) || !validCSBHeader(actor) || !ecsHeatStackName.MatchString(p.SourceName) {
		return uncertain, nil, nil
	}
	if id == "" {
		candidate, ok := h.lookup(ctx, p, actor, attempt)
		if !ok {
			return uncertain, nil, nil
		}
		if row, _ := h.read(ctx, p, actor, attempt, candidate); row == nil {
			return uncertain, nil, nil
		}
		return CSBStackReceipt{Outcome: CSBStackAccepted, ID: candidate}, nil, nil
	}
	if !componentUID.MatchString(id) {
		return uncertain, nil, nil
	}
	stack, status := h.read(ctx, p, actor, attempt, id)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return CSBStackReceipt{Outcome: CSBStackRejected, ID: id}, nil, nil
	}
	if stack == nil {
		return uncertain, nil, nil
	}
	switch ecrAttribute(stack, "stack_status") {
	case "CREATE_COMPLETE":
		hosts, ok := ecsHeatHosts(stack, p.hostNames())
		if !ok {
			return CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: "outputs-pending"}, nil, nil
		}
		return CSBStackReceipt{Outcome: CSBStackSucceeded, ID: id, Status: "CREATE_COMPLETE", Terminal: true}, hosts, nil
	case "CREATE_FAILED", "ROLLBACK_COMPLETE", "ROLLBACK_FAILED", "DELETE_COMPLETE", "DELETE_FAILED":
		return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Status: "FAILED", Terminal: true}, nil, nil
	default:
		return CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: "running"}, nil, nil
	}
}
func (h *ecsHeatSite) confirm(ctx context.Context, p ECSPlan, actor, attempt, id string) (bool, error) {
	if !componentUID.MatchString(id) {
		return false, nil
	}
	stack, _ := h.read(ctx, p, actor, attempt, id)
	if stack == nil {
		return false, nil
	}
	// A fully rolled back creation can be retried without treating a partial set
	// of live Nova instances as another independently successful attempt.
	return ecrAttribute(stack, "stack_status") == "ROLLBACK_COMPLETE" || ecrAttribute(stack, "stack_status") == "DELETE_COMPLETE", nil
}
func ecsHeatHosts(stack map[string]json.RawMessage, names []string) ([]ECSHost, bool) {
	var outputs []json.RawMessage
	if json.Unmarshal(stack["outputs"], &outputs) != nil {
		return nil, false
	}
	var material []json.RawMessage
	seen := false
	for _, v := range outputs {
		item, ok := ecrObject(v)
		if !ok {
			return nil, false
		}
		if ecrAttribute(item, "output_key") == "hosts" {
			if seen || json.Unmarshal(item["output_value"], &material) != nil {
				return nil, false
			}
			seen = true
		}
	}
	if !seen || len(material) != len(names) {
		return nil, false
	}
	byName := map[string]ECSHost{}
	ids, ips := map[string]bool{}, map[string]bool{}
	for _, raw := range material {
		item, ok := ecrObject(raw)
		if !ok {
			return nil, false
		}
		id, name, ip := ecrAttribute(item, "id"), ecrAttribute(item, "hostName"), ecrAttribute(item, "ip")
		address, err := netip.ParseAddr(ip)
		if !componentUID.MatchString(id) || name == "" || err != nil || address.Zone() != "" || address.IsUnspecified() || address.IsMulticast() {
			return nil, false
		}
		ip = address.Unmap().String()
		if _, exists := byName[name]; exists || ids[id] || ips[ip] {
			return nil, false
		}
		byName[name] = ECSHost{ID: id, Name: name, IP: ip}
		ids[id] = true
		ips[ip] = true
	}
	hosts := make([]ECSHost, len(names))
	for i, name := range names {
		v, ok := byName[name]
		if !ok {
			return nil, false
		}
		hosts[i] = v
	}
	return hosts, true
}
