package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

func (p *Provider) submitECR(ctx context.Context, app, binding, actor, attempt string, repo ECRRepository,
	beforeSend func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	if err := p.prepareECR(app, binding, repo); err != nil {
		return notSent, err
	}
	if !validXACAttempt(attempt) {
		return notSent, errECRTarget
	}
	req, err := p.ecr.request(ctx, actor, repo, "")
	if err != nil {
		return notSent, err
	}
	req.Header.Set(xacRequestIDHeader, attempt)
	if beforeSend == nil || ctx.Err() != nil {
		return notSent, ctx.Err()
	}
	allowed, err := beforeSend(ctx)
	if !allowed || err != nil {
		return notSent, err
	}

	// Once the durable marker is set, any ambiguous response needs
	// reconciliation. The adapter never retries a modifying request.
	reply, outcome := p.ecr.sendECR(req)
	if outcome != "" {
		return CSBStackReceipt{Outcome: outcome, Terminal: outcome == CSBStackRejected}, nil
	}
	id := ecrAttribute(reply.attributes, "repoId", "repo_id")
	if !reply.identity(p.ecr.app, p.ecr.environment, actor, id, repo, attempt) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	if reply.outcome != "" {
		// A denial paired with an assigned repository is not definitive.
		if id != "" {
			return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
		}
		return CSBStackReceipt{Outcome: reply.outcome, Terminal: reply.outcome == CSBStackRejected}, nil
	}
	if !validECRID(id) || p.ecr.privateText(id) || id == attempt {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
}

func (p *Provider) queryECR(ctx context.Context, app, binding, actor, id string, repo ECRRepository) (CSBStackReceipt, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	if err := p.prepareECR(app, binding, repo); err != nil {
		return notSent, err
	}
	if !validECRID(id) || p.ecr.privateText(id) {
		return notSent, errECRTarget
	}
	req, err := p.ecr.request(ctx, actor, repo, id)
	if err != nil {
		return notSent, err
	}
	reply, outcome := p.ecr.sendECR(req)
	result := CSBStackReceipt{ID: id, Outcome: outcome}
	if outcome != "" {
		result.Terminal = outcome == CSBStackRejected
		return result, nil
	}
	if !reply.identity(p.ecr.app, p.ecr.environment, actor, id, repo, "") {
		result.Outcome = CSBStackUnknown
		return result, nil
	}
	if reply.outcome != "" {
		result.Outcome, result.Terminal = reply.outcome, reply.outcome == CSBStackRejected
		return result, nil
	}
	if reply.attributes == nil {
		result.Outcome = CSBStackUnknown
		return result, nil
	}
	switch ecrAttribute(reply.attributes, "status") {
	case "ready":
		result.Outcome, result.Terminal, result.Status = CSBStackSucceeded, true, "ready"
	case "createError":
		result.Outcome, result.Terminal, result.Status = CSBStackFailed, true, "createError"
	default:
		// Unknown and absent original lifecycle states remain pending.
		result.Outcome = CSBStackWaiting
		if ecrAttribute(reply.attributes, "status") == "creating" {
			result.Status = "creating"
		}
	}
	return result, nil
}

func (p *Provider) confirmECRRequest(ctx context.Context, app, binding, actor, id, attempt string, repo ECRRepository) (bool, error) {
	if err := p.prepareECR(app, binding, repo); err != nil {
		return false, err
	}
	if !validECRID(id) || p.ecr.privateText(id) || !validXACAttempt(attempt) || id == attempt {
		return false, errECRTarget
	}
	// A query must not supply the expected repo name or correlation ID. A
	// station that only returns the ordinary query's response cannot clear an
	// ambiguous create without these stored attributes.
	req, err := p.ecr.request(ctx, actor, repo, id)
	if err != nil {
		return false, err
	}
	reply, outcome := p.ecr.sendECR(req)
	if outcome == CSBStackRejected || reply.outcome == CSBStackRejected {
		return false, nil
	}
	if outcome != "" || reply.outcome != "" {
		return false, errECRVerify
	}
	if !reply.identity(p.ecr.app, p.ecr.environment, actor, id, repo, attempt) {
		return false, nil
	}
	return ecrAttribute(reply.attributes, "repoId", "repo_id") == id &&
		ecrAttribute(reply.attributes, "repoName", "repo_name") == repo.RepoName &&
		ecrAttribute(reply.attributes, "request_id", "requestId", "liveops_request_id", "liveopsRequestId") == attempt, nil
}

func (site *ECRProvider) request(ctx context.Context, actor string, repo ECRRepository, id string) (*http.Request, error) {
	if !validCSBHeader(actor) {
		return nil, errECRTarget
	}
	authorization := site.authorization[repo.scope()]
	if authorization == "" {
		return nil, errECRTarget
	}
	var body []byte
	if id == "" {
		var err error
		attributes := document{"repoName": repo.RepoName, "hedsRegionCode": repo.Region, "hedsPartitionCode": repo.Partition, "readonly": repo.Readonly}
		// Optional original DTO properties disappear from the JSON wire when
		// omitted. An explicitly authored empty string is still transmitted.
		if !repo.OmitRepoType {
			attributes["repoType"] = repo.RepoType
		}
		if !repo.OmitRepoDesc {
			attributes["repoDesc"] = repo.RepoDesc
		}
		body, err = json.Marshal(document{"data": document{"type": "repo", "attributes": attributes}})
		if err != nil {
			return nil, errECRTarget
		}
	} else {
		body = []byte("{}")
	}
	req, err := http.NewRequestWithContext(ctx, site.method, site.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errECRRegistration
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", site.app)
	req.Header.Set("userid", actor)
	req.Header.Set("Authorization", authorization)
	req.Header.Set("project_id", repo.ProjectID)
	req.Header.Set("account_id", repo.AccountID)
	if id == "" {
		req.Header.Set("appKey", site.createKey)
	} else {
		req.Header.Set("appKey", site.queryKey)
		req.Header.Set("repo_id", id)
	}
	return req, nil
}

func (site *ECRProvider) sendECR(req *http.Request) (ecrResponse, CSBStackOutcome) {
	res, err := site.client.Do(req)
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
	reply, valid := decodeECRResponse(raw)
	if !valid {
		return ecrResponse{}, CSBStackUnknown
	}
	return reply, ""
}

type ecrResponse struct {
	attributes map[string]json.RawMessage
	rows       []map[string]json.RawMessage
	outcome    CSBStackOutcome
}

func decodeECRResponse(raw []byte) (ecrResponse, bool) {
	var reply ecrResponse
	attributes := false
	for level := range 4 {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			break
		}
		if raw[0] == '"' {
			var wrapped string
			if json.Unmarshal(raw, &wrapped) != nil {
				return reply, false
			}
			raw = []byte(wrapped)
		}
		row, ok := ecrObject(raw)
		if !ok {
			return reply, false
		}
		reply.rows = append(reply.rows, row)
		outcome := ecrEnvelopeOutcome(row, attributes)
		if outcome == CSBStackUnknown || outcome == CSBStackRejected && reply.outcome == "" {
			reply.outcome = outcome
		}
		if attributes {
			reply.attributes = row
			return reply, true
		}
		data, attrs := row["data"], row["attributes"]
		switch {
		case level > 0 && attrs != nil:
			if data != nil {
				return reply, false
			}
			raw, attributes = attrs, true
		case level < 2:
			raw = data
		default:
			return reply, data == nil
		}
	}
	return reply, len(reply.rows) != 0
}

func ecrEnvelopeOutcome(row map[string]json.RawMessage, attributes bool) CSBStackOutcome {
	var rejected bool
	for name, field := range row {
		var value any
		if json.Unmarshal(field, &value) != nil {
			return CSBStackUnknown
		}
		text, _ := ecrScalar(field)
		switch strings.ToLower(name) {
		case "code", "errorcode", "error_code", "httpstatus", "http_status", "statuscode", "status_code":
			if value == nil || value == "" || text == "200" || text == "0" || text == "0000" {
				continue
			}
			status, err := strconv.Atoi(text)
			if err != nil || !csbStackHTTPRejection(status) && status != 201 {
				return CSBStackUnknown
			}
			rejected = true
		case "success", "ok":
			if strings.EqualFold(text, "false") || string(field) == "false" {
				rejected = true
			} else if !strings.EqualFold(text, "true") && string(field) != "true" {
				return CSBStackUnknown
			}
		case "error", "errors", "iserror", "haserror":
			rejected = rejected || !iacReplyEmptyError(value)
		case "msg":
			if !attributes && row["attributes"] == nil && (row["data"] == nil || string(row["data"]) == "null") && !iacReplyEmptyError(value) {
				rejected = true
			}
		}
	}
	if rejected {
		return CSBStackRejected
	}
	return ""
}

func ecrObject(raw []byte) (map[string]json.RawMessage, bool) {
	fields, err := decodeModelFileSignatureObject(raw)
	if err != nil {
		return nil, false
	}
	names := make(map[string]struct{}, len(fields))
	for name := range fields {
		folded := strings.ToLower(name)
		if _, duplicate := names[folded]; duplicate {
			return nil, false
		}
		names[folded] = struct{}{}
	}
	return fields, true
}

func ecrScalar(v json.RawMessage) (string, bool) {
	var text string
	if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &text) == nil {
		return text, true
	}
	var n json.Number
	if json.Unmarshal(v, &n) == nil && n != "" {
		return n.String(), true
	}
	return "", false
}

func ecrAttribute(row map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if text, ok := ecrScalar(row[key]); ok {
			return text
		}
	}
	return ""
}

func (reply ecrResponse) identity(app, env, actor, id string, repo ECRRepository, attempt string) bool {
	for _, row := range reply.rows {
		for name, field := range row {
			var expected string
			switch strings.ToLower(name) {
			case "repoid", "repo_id", "id":
				expected = id
			case "reponame", "repo_name":
				expected = repo.RepoName
			case "projectid", "project_id":
				expected = repo.ProjectID
			case "accountid", "account_id":
				expected = repo.AccountID
			case "hedsregioncode", "heds_region_code", "region":
				expected = repo.Region
			case "hedspartitioncode", "heds_partition_code", "partition":
				expected = repo.Partition
			case "appid", "app_id":
				expected = app
			case "userid", "user_id":
				expected = actor
			case "environment", "environmentid", "environment_id", "env":
				expected = env
			case "requestid", "request_id", "liveopsrequestid", "liveops_request_id":
				if attempt == "" {
					continue
				}
				expected = attempt
			default:
				continue
			}
			if value, ok := ecrScalar(field); !ok || expected == "" || value != expected {
				return false
			}
		}
	}
	return true
}

func (site *ECRProvider) privateText(value string) bool {
	if value == site.createKey || value == site.queryKey {
		return true
	}
	for _, secret := range site.authorization {
		if strings.Contains(value, secret) {
			return true
		}
		fields := strings.Fields(secret)
		if len(fields) > 1 && strings.Contains(value, fields[len(fields)-1]) {
			return true
		}
	}
	return false
}
