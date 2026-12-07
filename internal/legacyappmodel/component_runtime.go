package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

func componentDouble(x float64) string {
	a := math.Abs(x)
	if a != 0 && (a < 0.001 || a >= 1e7) {
		parts := strings.SplitN(strconv.FormatFloat(x, 'e', -1, 64), "e", 2)
		if !strings.Contains(parts[0], ".") {
			parts[0] += ".0"
		}
		exp, _ := strconv.Atoi(parts[1])
		return parts[0] + "E" + strconv.Itoa(exp)
	}
	s := strconv.FormatFloat(x, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func componentRuntimeBody(spec ComponentSpec) document {
	rolling := document{}
	container := document{"imageName": spec.ImageName, "limitCpu": ""}
	service := document{"status": spec.ServiceStatus, "ports": []any{}}
	content := document{"instances": strconv.Itoa(spec.Instances), "strategy": document{"type": "RollingUpdate", "rollingUpdate": rolling}, "containers": []any{container}, "service": service}
	attributes := document{"name": spec.Name, "type": spec.Type, "content": content}
	if spec.Description != nil {
		attributes["description"] = *spec.Description
	}
	if spec.ServiceType != nil {
		service["type"] = *spec.ServiceType
	}
	if spec.CPU != nil {
		container["cpu"] = componentDouble(*spec.CPU)
	}
	for _, field := range []struct {
		obj   document
		key   string
		value *int
	}{{rolling, "maxSurge", spec.MaxSurge}, {rolling, "maxUnavailable", spec.MaxUnavailable}, {container, "memory", spec.Memory}, {content, "minReadySeconds", spec.MinReadySeconds}} {
		if field.value != nil {
			field.obj[field.key] = strconv.Itoa(*field.value)
		}
	}
	return document{"data": document{"type": "component", "attributes": attributes}}
}

func (site *componentSite) componentRequest(ctx context.Context, actor string, m *modelComponentStep, attempt, id string) (*http.Request, error) {
	r := site.runtime
	if !site.matches(m) || r == nil || !validCSBHeader(actor) || !validXACAttempt(attempt) || id != "" && !validXACReceiptID(id) {
		return nil, errComponentTarget
	}
	body := []byte("{}")
	if id == "" {
		var err error
		body, err = json.Marshal(componentRuntimeBody(m.Spec))
		if err != nil {
			return nil, errComponentTarget
		}
	}
	req, err := http.NewRequestWithContext(ctx, r.method, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errComponentRegistration
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", site.app)
	req.Header.Set("userid", actor)
	req.Header.Set("authorization", r.authorization)
	h := m.Context
	hic, err := json.Marshal(document{"appid": r.hicApp, "benifitprojectid": h.BenefitApp, "enterpriseid": h.Enterprise, "accountid": h.Account})
	if err != nil {
		return nil, errComponentTarget
	}
	req.Header.Set("x-hic-info", string(hic))
	if id == "" {
		req.Header.Set("clusterId", m.Spec.ClusterID)
		req.Header.Set("appKey", r.createKey)
		req.Header.Set(xacRequestIDHeader, attempt)
	} else {
		req.Header.Set("jobId", id)
		req.Header.Set("appKey", r.queryKey)
	}
	return req, nil
}

func (r *componentRuntime) exchange(req *http.Request) (ecrResponse, CSBStackOutcome) {
	res, err := r.client.Do(req)
	if err != nil {
		return ecrResponse{}, CSBStackUnknown
	}
	defer res.Body.Close()
	if csbStackHTTPRejection(res.StatusCode) {
		return ecrResponse{}, CSBStackRejected
	}
	if res.StatusCode != http.StatusOK {
		return ecrResponse{}, CSBStackUnknown
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxCSBStackBody+1))
	if err != nil || len(raw) > maxCSBStackBody || !utf8.Valid(raw) {
		return ecrResponse{}, CSBStackUnknown
	}
	reply, ok := decodeECRResponse(raw)
	if !ok || len(reply.rows) == 0 {
		return ecrResponse{}, CSBStackUnknown
	}
	if field, has := reply.rows[0]["code"]; has {
		code, ok := ecrScalar(field)
		if !ok {
			return reply, CSBStackUnknown
		}
		if code != "200" {
			return reply, CSBStackRejected
		}
	}
	return reply, reply.outcome
}

// Known IDs are scoped by the durable receipt. Attaching a new ID after an
// ambiguous create also requires independent request, name and cluster echoes.
func (site *componentSite) runtimeIdentity(reply ecrResponse, m *modelComponentStep, actor, attempt, id string, strict bool) bool {
	var seenID, seenAttempt, seenName, seenCluster bool
	for _, row := range reply.rows {
		for key, v := range row {
			var want string
			switch strings.ToLower(key) {
			case "jobid", "job_id", "componentjobid":
				want = id
				seenID = true
			case "clusterid", "cluster_id":
				want = m.Spec.ClusterID
				seenCluster = true
			case "componentname", "component_name", "name":
				want = m.Spec.Name
				seenName = true
			case "requestid", "request_id", "liveopsrequestid", "liveops_request_id":
				want = attempt
				seenAttempt = true
			case "benifitprojectid", "benefitprojectid":
				want = m.Context.BenefitApp
			case "enterpriseid", "enterprise_id":
				want = m.Context.Enterprise
			case "accountid", "account_id":
				want = m.Context.Account
			case "userid", "user_id":
				want = actor
			default:
				continue
			}
			if actual, ok := ecrScalar(v); !ok || actual != want {
				return false
			}
		}
	}
	return !strict || seenID && seenAttempt && seenName && seenCluster
}

func (site *componentSite) validRemote(id, attempt string) bool {
	if !validXACReceiptID(id) || id == attempt {
		return false
	}
	r := site.runtime
	for _, secret := range []string{r.authorization, r.createKey, r.queryKey, strings.TrimPrefix(r.authorization, "Bearer ")} {
		if secret != "" && (id == secret || len(secret) >= 6 && strings.Contains(id, secret)) {
			return false
		}
	}
	return true
}
func (site *componentSite) submitRuntime(ctx context.Context, actor, attempt string, m *modelComponentStep, before func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	req, err := site.componentRequest(ctx, actor, m, attempt, "")
	if err != nil || before == nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errComponentTarget
	}
	if err = ctx.Err(); err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	allowed, err := before(ctx)
	if err != nil || !allowed {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	reply, outcome := site.runtime.exchange(req)
	id := ecrAttribute(reply.attributes, "jobId")
	if outcome != "" {
		// A denial carrying an apparent deployment ID is contradictory.
		if id != "" {
			outcome = CSBStackUnknown
		}
		return CSBStackReceipt{Outcome: outcome}, nil
	}
	if !site.validRemote(id, attempt) || !site.runtimeIdentity(reply, m, actor, attempt, id, false) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
}
func (site *componentSite) queryRuntime(ctx context.Context, actor, attempt, id string, m *modelComponentStep, strict bool) (CSBStackReceipt, bool) {
	receipt := CSBStackReceipt{Outcome: CSBStackUnknown, ID: id}
	if !site.validRemote(id, attempt) {
		return receipt, false
	}
	req, err := site.componentRequest(ctx, actor, m, attempt, id)
	if err != nil {
		return receipt, false
	}
	reply, outcome := site.runtime.exchange(req)
	if !site.runtimeIdentity(reply, m, actor, attempt, id, strict) {
		return receipt, false
	}
	if outcome != "" {
		receipt.Outcome = outcome
		if reply.attributes != nil && ecrAttribute(reply.attributes, "status") != "" {
			receipt.Outcome = CSBStackUnknown
		}
		return receipt, false
	}
	raw := reply.attributes["status"]
	state, ok := ecrScalar(raw)
	if !ok && raw != nil && string(raw) != "null" {
		return receipt, false
	}
	receipt.Status = state
	switch state {
	case "4":
		receipt.Outcome, receipt.Terminal = CSBStackSucceeded, true
	case "5", "6":
		receipt.Outcome, receipt.Terminal = CSBStackFailed, true
	case "":
		receipt.Outcome = CSBStackRejected
	default:
		receipt.Outcome = CSBStackWaiting
		if n, err := strconv.ParseUint(state, 10, 32); err != nil || len(state) > 8 || strconv.FormatUint(n, 10) != state {
			receipt.Status = "running"
		}
	}
	return receipt, reply.attributes != nil && state != ""
}
