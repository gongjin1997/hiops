package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const xacMissingID CSBStackOutcome = "xac-missing-id"

const xacRequestIDHeader = "X-LiveOps-Request-ID"

func validXACAttempt(attempt string) bool {
	if len(attempt) != 32 {
		return false
	}
	_, err := hex.DecodeString(attempt)
	return err == nil
}

func (p *Provider) checkXACTemplate(ctx context.Context, app, binding, actor string, spec xacModelSpec) (bool, error) {
	target, err := p.xacTarget(app, binding, spec, true)
	if err != nil {
		return false, err
	}
	body, err := buildXACValidationBody(spec.Template, spec.Inputs, spec.Outputs)
	if err != nil {
		return false, err
	}
	reg := p.xac
	req, err := reg.request(ctx, http.MethodPost, reg.config.ValidateKey, actor, "", body)
	if err != nil {
		return false, err
	}
	status, reply, complete := reg.send(req)
	if csbStackHTTPRejection(status) {
		return false, nil
	}
	if status != http.StatusOK || !complete {
		return false, errXACVerify
	}
	envelope, valid := readXACResponse(reply)
	if !valid || !reg.replyIdentity(envelope, target.StackName, "") {
		return false, errXACVerify
	}
	if envelope.outcome == CSBStackRejected {
		return false, nil
	}
	if envelope.outcome == CSBStackUnknown {
		return false, errXACVerify
	}
	if value, ok := envelope.attributes["is_legal"].(bool); ok {
		return value, nil
	}
	// Fastjson getBoolean also accepts the common string boolean encoding.
	switch envelope.attributes.string("is_legal") {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	}
	return false, errXACVerify
}

func (p *Provider) submitXAC(ctx context.Context, app, binding, actor string, spec xacModelSpec,
	beforeSend func(context.Context) (bool, error), attempt ...string) (CSBStackReceipt, error) {
	if len(attempt) > 1 || len(attempt) == 1 && !validXACAttempt(attempt[0]) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errXACTarget
	}
	target, body, err := p.renderXACDeploy(app, binding, spec)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	reg := p.xac
	req, err := reg.request(ctx, http.MethodPost, reg.config.CreateKey, actor, "", body)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	if len(attempt) == 1 {
		req.Header.Set(xacRequestIDHeader, attempt[0])
	}
	legal, err := p.checkXACTemplate(ctx, app, binding, actor, spec)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	if !legal {
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true}, nil
	}
	if beforeSend == nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, nil
	}
	allowed, err := beforeSend(ctx)
	if err != nil || !allowed {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	status, reply, complete := reg.send(req)
	if csbStackHTTPRejection(status) {
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true}, nil
	}
	if status != http.StatusOK || !complete {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	envelope, valid := readXACResponse(reply)
	id, idErr := parseXACDeployReceipt(document{"data": document{"data": document{"attributes": envelope.attributes}}})
	if !valid || !reg.replyIdentity(envelope, target.StackName, id) {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	if envelope.outcome == CSBStackRejected {
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true}, nil
	}
	if envelope.outcome == CSBStackUnknown {
		return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
	}
	if idErr != nil || !validXACReceiptID(id) {
		return CSBStackReceipt{Outcome: xacMissingID}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
}

// Confirm through the registered read endpoint without sending the expected
// request ID, so an old service's echoed headers cannot satisfy confirmation.
func (p *Provider) confirmXACRequest(ctx context.Context, app, binding, actor, id, attempt string, spec xacModelSpec) (bool, error) {
	target, err := p.xacTarget(app, binding, spec, false)
	if err != nil || !validXACReceiptID(id) || !validXACAttempt(attempt) {
		return false, errXACTarget
	}
	reg := p.xac
	req, err := reg.request(ctx, reg.config.Method, reg.config.QueryKey, actor, id, nil)
	if err != nil {
		return false, err
	}
	status, reply, complete := reg.send(req)
	if csbStackHTTPRejection(status) {
		return false, nil
	}
	if status != http.StatusOK || !complete {
		return false, errXACVerify
	}
	envelope, valid := readXACResponse(reply)
	if !valid || envelope.outcome != "" || !reg.replyIdentity(envelope, target.StackName, id) {
		return false, nil
	}
	confirmedID, ok := xacScalar(envelope.attributes["job_id"])
	if !ok || confirmedID != id || envelope.attributes["stack_name"] != target.StackName {
		return false, nil
	}
	seen := false
	for _, row := range envelope.rows {
		for key, value := range row {
			if strings.EqualFold(key, "request_id") || strings.EqualFold(key, "liveops_request_id") {
				if value != attempt {
					return false, nil
				}
			}
		}
	}
	for _, key := range []string{"request_id", "liveops_request_id"} {
		seen = seen || envelope.attributes[key] == attempt
	}
	return seen, nil
}

func (p *Provider) queryXAC(ctx context.Context, app, binding, actor, id string, spec xacModelSpec) (CSBStackReceipt, error) {
	target, err := p.xacTarget(app, binding, spec, false)
	if err != nil || !validXACReceiptID(id) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errXACTarget
	}
	reg := p.xac
	req, err := reg.request(ctx, reg.config.Method, reg.config.QueryKey, actor, id, nil)
	if err != nil {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, err
	}
	status, reply, complete := reg.send(req)
	if csbStackHTTPRejection(status) {
		return CSBStackReceipt{Outcome: CSBStackRejected, ID: id}, nil
	}
	if status != http.StatusOK || !complete {
		return CSBStackReceipt{Outcome: CSBStackUnknown, ID: id}, nil
	}
	envelope, valid := readXACResponse(reply)
	if !valid || !reg.replyIdentity(envelope, target.StackName, id) {
		return CSBStackReceipt{Outcome: CSBStackUnknown, ID: id}, nil
	}
	if envelope.outcome != "" {
		return CSBStackReceipt{Outcome: envelope.outcome, ID: id}, nil
	}
	result, err := parseXACJobStatus(document{"data": document{"data": document{"attributes": envelope.attributes}}})
	out := CSBStackReceipt{ID: id, Status: result.Status}
	if err != nil && !errors.Is(err, errXACStatusMessages) {
		out.Outcome = CSBStackUnknown
		return out, nil
	}
	out.Message = redactXACMessage(result.Message, reg.config.Authorization, spec.Inputs)

	switch result.State {
	case xacJobUnavailable, xacJobWaiting, xacJobRunning:
		out.Outcome = CSBStackWaiting
	case xacJobFailed:
		out.Outcome, out.Terminal = CSBStackFailed, true
	case xacJobSucceeded:
		out.Outcome, out.Terminal = CSBStackSucceeded, true
		out.Outputs = registeredXACOutputs(target.Outputs, result.Outputs)
	}
	return out, nil
}

func validXACReceiptID(id string) bool {
	return len(id) <= 256 && id != "." && id != ".." && validCSBHeader(id)
}

func registeredXACOutputs(allowed []CSBStackParameter, outputs []xacOutput) map[string]any {
	result := make(map[string]any)
	for _, output := range outputs {
		for _, registered := range allowed {
			if output.Key == registered.Key {
				result[output.Key] = output.Value
				break
			}
		}
	}
	return result
}

func (p *XACProvider) request(ctx context.Context, method, key, actor, id string, body document) (*http.Request, error) {
	if !validCSBHeader(actor) {
		return nil, errXACActor
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, errXACTemplate
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, p.config.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errXACRegistration
	}
	// A modifying request must not be repeated by redirect or transport replay.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", p.config.LocalApp)
	req.Header.Set("userid", actor)
	req.Header.Set("appKey", key)
	for name, value := range xacHeaders(p.config.LocalApp, actor, p.config.TargetEnvironment, p.config.Authorization, id) {
		if text, ok := value.(string); ok {
			req.Header.Set(name, text)
		} else {
			raw, err := json.Marshal(value)
			if err != nil {
				return nil, errXACRegistration
			}
			req.Header.Set(name, string(raw))
		}
	}
	return req, nil
}

func (p *XACProvider) send(req *http.Request) (int, document, bool) {
	response, err := p.client.Do(req)
	if err != nil {
		return 0, nil, false
	}
	defer response.Body.Close()
	status := response.StatusCode
	if status != http.StatusOK {
		return status, nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxXACRenderedTemplate+1))
	if err != nil || len(raw) > maxXACRenderedTemplate {
		return status, nil, false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return status, nil, true
	}
	reply, err := decodeESImportObject(raw)
	return status, reply, err == nil
}

type xacResponse struct {
	rows       []document
	attributes document
	outcome    CSBStackOutcome
}

func readXACResponse(root document) (xacResponse, bool) {
	response := xacResponse{rows: []document{root}}
	row := root
	for range 2 {
		var ok bool
		row, ok = xacResponseObject(row["data"])
		if !ok {
			return response, false
		}
		if row == nil {
			break
		}
		response.rows = append(response.rows, row)
		if attr, hasAttributes := row["attributes"]; hasAttributes {
			if row["data"] != nil {
				return response, false
			}
			response.attributes, ok = xacResponseObject(attr)
			if !ok {
				return response, false
			}
			response.rows = append(response.rows, response.attributes)
			break
		}
	}
	for _, level := range response.rows {
		switch xacResponseOutcome(level) {
		case CSBStackRejected:
			response.outcome = CSBStackRejected
		case CSBStackUnknown:
			response.outcome = CSBStackUnknown
			return response, true
		}
	}
	return response, true
}

func xacResponseObject(value any) (document, bool) {
	if text, ok := value.(string); ok {
		row, err := decodeESImportObject([]byte(text))
		return row, err == nil
	}
	return xacWireObject(value)
}

func xacResponseOutcome(row document) CSBStackOutcome {
	var rejected bool
	for key, v := range row {
		switch strings.ToLower(key) {
		case "code", "errorcode", "error_code":
			code := row.string(key)
			if v != nil && v != "" && code != "200" && code != "0000" && code != "0" {
				n, err := strconv.Atoi(code)
				if err != nil || !csbStackHTTPRejection(n) {
					return CSBStackUnknown
				}
				rejected = true
			}
		case "error", "errors", "iserror", "haserror":
			rejected = rejected || !iacReplyEmptyError(v)
		case "success", "ok":
			if v == false || strings.EqualFold(row.string(key), "false") {
				rejected = true
			} else if v != true && !strings.EqualFold(row.string(key), "true") {
				return CSBStackUnknown
			}
		case "httpstatus", "http_status", "statuscode", "status_code":
			n, err := strconv.Atoi(row.string(key))
			if csbStackHTTPRejection(n) {
				rejected = true
			} else if err != nil || n < 200 || n >= 300 {
				return CSBStackUnknown
			}
		}
	}
	if rejected {
		return CSBStackRejected
	}
	return ""
}

func (p *XACProvider) replyIdentity(reply xacResponse, stack, id string) bool {
	for _, row := range reply.rows {
		for key, value := range row {
			var expected string
			switch strings.ToLower(key) {
			case "jobid", "job_id", "id":
				// A reply may omit the job ID on detail, but any provided ID must match.
				expected = id
			case "appid", "app_id":
				expected = p.config.LocalApp
			case "env", "environment":
				expected = p.config.TargetEnvironment
			case "stackname", "stack_name":
				expected = stack
			default:
				continue
			}
			actual, ok := xacScalar(value)
			if !ok || actual != expected {
				return false
			}
		}
	}
	return true
}
