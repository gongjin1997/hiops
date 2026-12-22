package apicall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/outbound"
)

const platformTarget = "platform"

func (*Platform) Type() string       { return execution.APICallType }
func (*Platform) TargetsHosts() bool { return false }
func (p *Platform) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{Type: execution.APICallType, DisplayName: "平台接口调用", Category: "external", Description: "按当前环境的 HTTPS 规则调用一次，只保留结果状态", Implemented: p.ready(), Available: p.ready(), Requires: []string{"api_call_rule"}}
}
func (p *Platform) Validate(_ context.Context, input json.RawMessage) error {
	var e envelope
	if !p.ready() || json.Unmarshal(input, &e) != nil || len(e.Sealed) == 0 {
		return unavailable
	}
	return nil
}
func (p *Platform) ExpandTargets(ctx context.Context, r execution.ExpandRequest) ([]execution.TargetSpec, error) {
	if err := p.Validate(ctx, r.StepInput); err != nil {
		return nil, err
	}
	return []execution.TargetSpec{{Key: platformTarget, Kind: execution.TargetExternal}}, nil
}
func (*Platform) IdempotencyKey(r execution.DispatchRequest) string {
	r.AttemptNo = 0
	return execution.DefaultIdempotencyKey(r)
}

// A synchronous HTTP service has no universal status or cancellation API.
// Polling/reconciliation must never repeat the original request.
func (*Platform) Query(context.Context, execution.QueryRequest) (execution.QueryResult, error) {
	return execution.QueryResult{Status: execution.StatusUnconfirmed, Message: execution.ErrAPICallUnknown.Error()}, nil
}
func (*Platform) Cancel(context.Context, execution.CancelRequest) error        { return nil }
func (*Platform) RevokeCleanup(context.Context, execution.CancelRequest) error { return nil }

type receipt struct {
	State      string `json:"state"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
}

func outcome(status, ref, msg string, code int) execution.DispatchResult {
	state := status
	if ref == "" {
		state = "not_sent"
	}
	safe, _ := json.Marshal(receipt{State: state, HTTPStatus: code})
	return execution.DispatchResult{Done: true, Status: status, ExternalRef: ref, Receipt: safe, Output: safe, Message: msg}
}

func (p *Platform) Dispatch(ctx context.Context, r execution.DispatchRequest) (execution.DispatchResult, error) {
	denied := outcome(execution.StatusFailed, "", "接口调用未发送，请重新核对环境、授权、规则和出站策略", 0)
	if !p.ready() || r.TargetKey != platformTarget || r.TargetKind != execution.TargetExternal || r.AttemptNo < 1 ||
		r.RunID == "" || r.StepID == "" || r.TargetID == "" || p.IdempotencyKey(r) != r.IdempotencyKey {
		return denied, nil
	}
	scope := Scope{Env: r.EnvID, App: p.app(r.EnvID), Actor: r.Actor, Step: r.StepKey}
	pl, err := p.open(scope, r.StepInput)
	if err != nil {
		return denied, nil
	}
	timeout := time.Duration(pl.Timeout) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A revoked principal or changed rule must not trigger even a DNS lookup.
	tx, err := p.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return denied, nil
	}
	var checkedURL string
	err = p.verify(ctx, tx, scope, pl, false, func(n NormalizedStepInput) error { checkedURL = n.APIURL; return nil })
	tx.Rollback()
	if err != nil || outbound.CheckPurposeURL(ctx, nil, apiPurpose(), checkedURL) != nil {
		return denied, nil
	}

	var req *http.Request
	var expected NormalizedStepInput
	err = execution.ReserveAPICall(ctx, p.DB, r, func(tx *sql.Tx) error {
		return p.verify(ctx, tx, scope, pl, true, func(n NormalizedStepInput) error {
			if n.APIURL != checkedURL || ctx.Err() != nil {
				return unavailable
			}
			request, err := http.NewRequestWithContext(ctx, n.Method, n.APIURL, strings.NewReader(n.EncodedBody))
			if err != nil || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Fragment != "" {
				return unavailable
			}
			for _, h := range n.Headers {
				request.Header.Set(h.Key, h.Value)
			}
			if n.ContentType != "" && request.Header.Get("Content-Type") == "" {
				request.Header.Set("Content-Type", n.ContentType)
			}
			request.Header.Set("Idempotency-Key", r.IdempotencyKey)
			kind, creds, err := LoadAPICallRuleAuthTx(ctx, tx, scope.App, n.Rule.ID, p.Key)
			if err != nil || kind != n.Rule.AuthType || ApplyAPICallAuth(request, []byte(n.EncodedBody), kind, creds, time.Now().UTC()) != nil {
				return unavailable
			}
			req, expected = request, n
			return nil
		})
	})
	ref := "api:" + r.IdempotencyKey
	unknown := outcome(execution.StatusUnconfirmed, ref, execution.ErrAPICallUnknown.Error(), 0)
	if errors.Is(err, execution.ErrAPICallUnknown) {
		return unknown, nil
	}
	if err != nil {
		return denied, nil
	}
	if req == nil || ctx.Err() != nil || !p.ready() {
		return unknown, nil
	}
	response, err := p.Send(req, timeout)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil || response == nil || response.Body == nil {
		return unknown, nil
	}
	code := response.StatusCode
	if code < 100 || code > 599 || code >= 300 && code < 400 {
		return unknown, nil
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, MaxStepResponseBytes+1))
	if err != nil || len(payload) > MaxStepResponseBytes || ctx.Err() != nil {
		return unknown, nil
	}
	ok := code >= 200 && code < 300
	if expected.SuccessCodeMode == SuccessCodeModeHTTPStatus {
		ok = code == expected.ExpectedHTTPStatus
	}
	for _, match := range expected.SuccessTexts {
		if !strings.Contains(string(payload), match) {
			ok = false
			break
		}
	}
	if !ok {
		return outcome(execution.StatusFailed, ref, "接口响应与预期不符，请先核对上游结果", code), nil
	}
	return outcome(execution.StatusSucceeded, ref, "接口响应已核验", code), nil
}

func apiPurpose() outbound.Purpose {
	return outbound.Purpose{Name: "deploy-sendapi", UserSupplied: true}
}

// SendHTTPS is the application adapter. Keep the policy dialer even after
// preflight, with no proxy, redirect, connection reuse, or transport override.
func SendHTTPS(req *http.Request, limit time.Duration) (*http.Response, error) {
	if req == nil || req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil || limit <= 0 || limit > execution.MaxAPICallSeconds*time.Second {
		return nil, unavailable
	}
	return outbound.NewClient(nil, apiPurpose(), limit, outbound.WithDisableKeepAlives(true), outbound.WithDisableCompression(true)).Do(req)
}
