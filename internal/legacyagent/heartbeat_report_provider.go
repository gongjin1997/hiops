package legacyagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

type HeartbeatReportOutcome string

const (
	HeartbeatReportAccepted     HeartbeatReportOutcome = "accepted"
	HeartbeatReportAcknowledged HeartbeatReportOutcome = "acknowledged"
	HeartbeatReportRejected     HeartbeatReportOutcome = "rejected"
	HeartbeatReportUnknown      HeartbeatReportOutcome = "unknown"
	HeartbeatReportNotSent      HeartbeatReportOutcome = "not-sent"
)

type HeartbeatReportReceipt struct {
	Outcome    HeartbeatReportOutcome
	HTTPStatus int
}

// AgentReportBinding identifies the actual report operation in this environment.
// Rotating the heartbeat reader's independent credentials leaves it unchanged.
func (p *HeartbeatProvider) AgentReportBinding(project, appID string) (string, bool) {
	if !p.Matches(project, appID) || p.config.ReportKey == "" {
		return "", false
	}
	key := sha256.Sum256([]byte(strings.Join([]string{"agent-heartbeat-report-v1", project, appID, p.config.URL, p.config.ReportKey}, "\x00")))
	return hex.EncodeToString(key[:]), true
}

// reportNewAgent sends one report for the exact host from a committed refresh.
// The caller holds the durable, single-dispatch claim for this host and binding.
func (p *HeartbeatProvider) reportNewAgent(ctx context.Context, project, appID, binding, actor string, host heartbeatHost) HeartbeatReportReceipt {
	identity, configured := p.AgentReportBinding(project, appID)
	if !configured || binding != identity || !heartbeatHeader(actor) || !hostNamePattern.MatchString(host.Name) || len(host.Name) > 64 ||
		!heartbeatIPv4(host.IP) || ctx.Err() != nil {
		return HeartbeatReportReceipt{Outcome: HeartbeatReportNotSent}
	}
	body, err := json.Marshal(cmdbReportHost{Name: host.Name, IP: host.IP})
	if err != nil {
		return HeartbeatReportReceipt{Outcome: HeartbeatReportNotSent}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.URL, bytes.NewReader(body))
	if err != nil {
		return HeartbeatReportReceipt{Outcome: HeartbeatReportNotSent}
	}
	// The reported operation uses its own appKey. No Basement token, read
	// credential acquisition, redirect or body replay applies to this POST.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", p.config.ReportKey)
	req.Header.Set("appid", appID)
	req.Header.Set("userid", actor)
	res, err := p.client.Do(req)
	if err != nil {
		return HeartbeatReportReceipt{Outcome: HeartbeatReportUnknown}
	}
	defer res.Body.Close()
	receipt := HeartbeatReportReceipt{Outcome: HeartbeatReportUnknown, HTTPStatus: res.StatusCode}
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		receipt.Outcome = HeartbeatReportRejected
	case http.StatusOK:
		const maxReportReceipt = 64 << 10
		data, err := io.ReadAll(io.LimitReader(res.Body, maxReportReceipt+1))
		if err != nil || len(data) > maxReportReceipt {
			return receipt
		}
		receipt.Outcome = readCMDBReportReceipt(data, appID, host)
	}
	return receipt
}

type cmdbReportHost struct {
	IP   string `json:"host_innerip"`
	Name string `json:"host_name"`
}

func readCMDBReportReceipt(payload []byte, appID string, host heartbeatHost) HeartbeatReportOutcome {
	if !utf8.Valid(payload) {
		return HeartbeatReportUnknown
	}
	fields := cmdbReceiptFields(payload)
	status := string(fields["status"])
	if (status == "-1" || status == "400") && string(fields["ret"]) == "-1" {
		return HeartbeatReportRejected
	}
	if code := string(fields["code"]); code != "" && code != "200" && code != `"200"` {
		return HeartbeatReportUnknown
	}
	if status != "200" || string(fields["ret"]) != "0" {
		if fields != nil && fields["status"] == nil && fields["ret"] == nil {
			return HeartbeatReportAcknowledged
		}
		return HeartbeatReportUnknown
	}
	data := fields["data"]
	if len(data) == 0 || string(data) == "null" {
		return HeartbeatReportAcknowledged
	}
	// CMDB's single-host save returns an object, while /host/report
	// returns a list. Both can be registered behind the original Runtime.
	single := data[0] == '{'
	if !single {
		var batch []json.RawMessage
		if err := json.Unmarshal(data, &batch); err != nil || len(batch) > 1 {
			return HeartbeatReportUnknown
		}
		if len(batch) == 0 {
			return HeartbeatReportAcknowledged
		}
		data = batch[0]
	}
	row := cmdbReceiptFields(data)
	if row == nil {
		return HeartbeatReportUnknown
	}
	owned := true
	for key, expected := range map[string]string{"appid": appID, "host_name": host.Name, "host_innerip": host.IP} {
		if row[key] == nil {
			owned = false
			continue
		}
		var actual string
		if err := json.Unmarshal(row[key], &actual); err != nil || actual != expected {
			return HeartbeatReportUnknown
		}
	}
	if !owned {
		return HeartbeatReportAcknowledged
	}
	if single {
		var id string
		if raw := row["id"]; raw != nil {
			if err := json.Unmarshal(raw, &id); err != nil {
				return HeartbeatReportUnknown
			}
		}
		if id == "" {
			return HeartbeatReportAcknowledged
		}
		if !heartbeatHeader(id) {
			return HeartbeatReportUnknown
		}
	}
	return HeartbeatReportAccepted
}

// Repeated fields make the claimed outcome or target ambiguous.
func cmdbReceiptFields(payload []byte) map[string]json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(payload))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}
		fields[name] = value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return nil
	}
	return fields
}
