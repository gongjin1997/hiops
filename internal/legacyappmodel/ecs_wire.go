package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

const ecsPlanIDHeader = "X-LiveOps-Plan-ID"

func csbSiteForECS(endpoint string) string {
	u, _ := url.Parse(endpoint)
	return csbSite(u)
}

func (s *ecsRegisteredSite) planID(plan ECSPlan, actor, attempt string) string {
	plan.AdminPass = ""
	return resourceNetworkID("ecs-application-attempt-v1", s.binding, actor, attempt, xacOutputDigest(plan))
}

func (s *ecsRegisteredSite) request(ctx context.Context, key, actor, attempt, id, planID string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.wire.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errECSRegistration
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", s.app)
	req.Header.Set("userid", actor)
	req.Header.Set("appKey", key)
	req.Header.Set("authorization", s.config.Authorization)
	if s.config.HICScope {
		tenant := eksRuntimeTenant{App: s.app, Enterprise: s.config.Enterprise, Account: s.config.Account, Benefit: s.config.Benefit}
		scope, _ := json.Marshal(tenant.hic(true))
		req.Header.Set("X-HIC-Info", string(scope))
	}
	if id != "" {
		req.Header.Set("id", id)
	}
	if s.config.RecoveryKey != "" || s.config.ImportKey != "" {
		req.Header.Set(xacRequestIDHeader, attempt)
		req.Header.Set(ecsPlanIDHeader, planID)
	}
	return req, nil
}

func (s *ecsRegisteredSite) applicationBody(p ECSPlan, importAuthorized bool) ([]byte, error) {
	components := make([]document, 0, p.Count)
	cloudInit := base64.StdEncoding.EncodeToString([]byte(s.config.CloudInit))
	rootVolume := document{"volumetype": p.RootType}
	if p.RootSize != nil {
		rootVolume["size"] = *p.RootSize
	}
	for _, name := range p.hostNames() {
		properties := document{
			"flavorRef": p.Flavor, "imageRef": p.ImageRef, "adminPass": p.AdminPass,
			"vpcid": p.VPC, "power_on": true, "availability_zone": p.AZ,
			"user_data": cloudInit, "nics": []document{{"subnet_id": p.Subnet}},
			"root_volume": rootVolume,
		}
		if p.DataType != "" {
			properties["data_volumes"] = []document{{"volumetype": p.DataType, "size": *p.DataSize, "extendparam": document{}}}
		}
		components = append(components, document{
			"name": name, "type": s.config.ComponentType, "properties": properties,
			"output": document{
				"id":   document{"description": "id", "value": document{}, "valuePath": "server::id"},
				"name": document{"description": "ecs主机名", "value": document{}, "valuePath": "server::name"},
				"ip":   document{"description": "ecs主机ip", "value": document{}, "valuePath": "server::addresses"},
			},
		})
	}
	importExist := "false"
	if importAuthorized {
		importExist = s.config.ImportExist
	}
	return json.Marshal(document{
		"kind": "Application", "apiVersion": "v3",
		"metadata": document{"name": p.SourceName, "region": p.Region, "importexist": importExist},
		"spec":     document{"components": components, "data": document{}},
	})
}

func (s *ecsRegisteredSite) submit(ctx context.Context, p ECSPlan, actor, attempt string, before func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	p, err := s.prepare(p)
	if err != nil {
		return notSent, err
	}
	if !validCSBHeader(actor) || !validXACAttempt(attempt) || before == nil ||
		p.AdminPass == "" || !utf8.ValidString(p.AdminPass) || len(p.AdminPass) > 1024 || strings.ContainsRune(p.AdminPass, 0) {
		return notSent, errECSDispatch
	}
	if s.backend != nil {
		return s.backend.submit(ctx, p, actor, attempt, before)
	}
	planID := s.planID(p, actor, attempt)
	importAuthorized := s.canImport(ctx, p, actor, attempt, "", planID)
	body, err := s.applicationBody(p, importAuthorized)
	if err != nil || len(body) > maxCSBStackBody {
		return notSent, errECSSiteSelection
	}
	req, err := s.request(ctx, s.config.CreateKey, actor, attempt, "", planID, body)
	if err != nil {
		return notSent, err
	}
	if err := ctx.Err(); err != nil {
		return notSent, err
	}
	allowed, err := before(ctx)
	if err != nil || !allowed {
		return notSent, err
	}
	raw, status := s.wire.exchange(req)
	if eksDefiniteRefusal(raw, status) {
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true}, nil
	}
	unknown := CSBStackReceipt{Outcome: CSBStackUnknown}
	if status != http.StatusOK {
		return unknown, nil
	}
	receipt, ok := parseECSReply(raw, ecsCreateReply)
	if !ok || !receipt.matches(s, p, actor, attempt, planID, "", ecsCreateReply) ||
		!s.validRemoteID(receipt.id, p.AdminPass, attempt) {
		return unknown, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: receipt.id}, nil
}

// The original ID query is retained. Recovery after an unacknowledged write
// uses a distinct registered read and requires the returned request and plan.
func (s *ecsRegisteredSite) observe(ctx context.Context, p ECSPlan, actor, attempt, id string) (CSBStackReceipt, []ECSHost, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	unknown := CSBStackReceipt{Outcome: CSBStackUnknown}
	p, err := s.prepare(p)
	if err != nil {
		return notSent, nil, err
	}
	if !validCSBHeader(actor) || !validXACAttempt(attempt) {
		return notSent, nil, errECSDispatch
	}
	if s.backend != nil {
		return s.backend.observe(ctx, p, actor, attempt, id)
	}
	if id != "" && !s.validRemoteID(id, p.AdminPass, attempt) {
		return notSent, nil, errECSDispatch
	}
	operation, key := ecsQueryReply, s.config.QueryKey
	if id == "" {
		operation, key = ecsRecoveryReply, s.config.RecoveryKey
		if key == "" {
			return unknown, nil, nil
		}
	}
	planID := s.planID(p, actor, attempt)
	req, err := s.request(ctx, key, actor, attempt, id, planID, []byte("{}"))
	if err != nil {
		return notSent, nil, err
	}
	raw, status := s.wire.exchange(req)
	if eksDefiniteRefusal(raw, status) {
		return CSBStackReceipt{Outcome: CSBStackRejected}, nil, nil
	}
	receipt, ok := parseECSReply(raw, operation)
	if status != http.StatusOK || !ok || !receipt.matches(s, p, actor, attempt, planID, id, operation) ||
		!s.validRemoteID(receipt.id, p.AdminPass, attempt) {
		return unknown, nil, nil
	}

	result, hosts, imported := s.evaluate(p, attempt, receipt)
	if imported && !s.canImport(ctx, p, actor, attempt, receipt.id, planID) {
		return unknown, nil, nil
	}
	return result, hosts, nil
}

// Query again before accepting a failed remote operation as retryable. Host
// observations in the worker remain tied to a single previously returned ID.
func (s *ecsRegisteredSite) confirm(ctx context.Context, p ECSPlan, actor, attempt, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	if s != nil && s.backend != nil {
		prepared, err := s.prepare(p)
		if err != nil || !validCSBHeader(actor) || !validXACAttempt(attempt) {
			return false, errECSDispatch
		}
		return s.backend.confirm(ctx, prepared, actor, attempt, id)
	}
	receipt, _, err := s.observe(ctx, p, actor, attempt, id)
	return err == nil && receipt.ID == id && receipt.Outcome == CSBStackFailed && receipt.Terminal &&
		receipt.Status != "INVALID_ADDRESSES" && receipt.ResourceCounts["success"] == 0 && receipt.ResourceCounts["imported"] == 0, err
}

func (s *ecsRegisteredSite) canImport(ctx context.Context, p ECSPlan, actor, attempt, id, planID string) bool {
	if !s.config.AllowImport || !strings.EqualFold(s.config.ImportExist, "true") ||
		len(s.config.ImportActors) != 0 && !slices.Contains(s.config.ImportActors, actor) {
		return false
	}
	if s.config.ImportKey == "" {
		return true
	}
	// The admission check uses the exact target names, account and location.
	// The receipt check adds the deployment ID to confirm the effective grant.
	body, err := json.Marshal(document{
		"sourceName": p.SourceName, "region": p.Region, "availability_zone": p.AZ, "vpcid": p.VPC,
		"subnetId": p.Subnet, "hosts": p.hostNames(),
	})
	if err != nil {
		return false
	}
	req, err := s.request(ctx, s.config.ImportKey, actor, attempt, id, planID, body)
	if err != nil {
		return false
	}
	raw, status := s.wire.exchange(req)
	if status != http.StatusOK {
		return false
	}
	receipt, ok := parseECSReply(raw, ecsImportReply)
	return ok && receipt.matches(s, p, actor, attempt, planID, id, ecsImportReply) && receipt.payload["importAuthorized"] == true
}

func (s *ecsRegisteredSite) validRemoteID(id, pass, attempt string) bool {
	if s == nil || !validCSBStackReceiptID(id) || id == attempt || s.wire != nil && s.wire.privateRemote(id) {
		return false
	}
	if heat, ok := s.backend.(*ecsHeatSite); ok && (!componentUID.MatchString(id) || id == heat.token) {
		return false
	}
	for _, value := range []string{s.config.RecoveryKey, s.config.ImportKey, pass, s.config.CloudInit, base64.StdEncoding.EncodeToString([]byte(s.config.CloudInit))} {
		if value != "" && (id == value || len(value) >= 6 && strings.Contains(id, value)) {
			return false
		}
	}
	return true
}
