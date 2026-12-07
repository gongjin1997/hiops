package legacyappmodel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// The provider lists clusters in the scope supplied in X-HIC-Info. Only the
// three lowercase legacy keys below are exported to the successor component.
type eksRuntimeTenant struct {
	App        string
	Enterprise string
	Account    string
	Benefit    string
}

func (p EKSPlan) runtimeTenant() eksRuntimeTenant {
	return eksRuntimeTenant{App: p["appid"], Enterprise: p["enterpriseid"], Account: p["accountid"], Benefit: p["benifitAppid"]}
}

func (h eksRuntimeTenant) valid() bool {
	return validECRID(h.App) && validECRID(h.Enterprise) && validECRID(h.Account) && validECRID(h.Benefit)
}

func (h eksRuntimeTenant) hic(includeApp bool) map[string]string {
	fields := map[string]string{"enterpriseid": h.Enterprise, "accountid": h.Account, "benifitprojectid": h.Benefit}
	if includeApp {
		fields["appid"] = h.App
	}
	return fields
}

type eksClusterRow struct {
	id, name, status, attempt string
	scoped                    bool
}

type eksRuntimeClusterList struct {
	rows []eksClusterRow
}

// Return the list only when every item is structurally identifiable. An error
// response or a partial/unreadable page cannot establish absence before create.
func decodeEKSClusterList(raw []byte, tenant eksRuntimeTenant) (eksRuntimeClusterList, bool) {
	var result eksRuntimeClusterList
	if !tenant.valid() {
		return result, false
	}
	data, ok := eksResponsePayload(raw)
	if !ok {
		return result, false
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '[' {
		return result, false
	}
	var entries []json.RawMessage
	if json.Unmarshal(data, &entries) != nil || len(entries) > 20000 {
		return result, false
	}
	result.rows = make([]eksClusterRow, 0, len(entries))
	for _, item := range entries {
		obj, ok := ecrObject(item)
		if !ok {
			return eksRuntimeClusterList{}, false
		}
		attrs, ok := ecrObject(obj["attributes"])
		if !ok {
			return eksRuntimeClusterList{}, false
		}
		name, ok := eksOptionalScalar(attrs, "clusterName")
		if !ok {
			return eksRuntimeClusterList{}, false
		}
		if name == "" {
			continue
		}
		id, idOK := eksOptionalScalar(attrs, "clusterId")
		status, statusOK := eksOptionalScalar(attrs, "status")
		attempt, echoOK := eksRequestEcho(obj, attrs)
		valid := idOK && (id == "" || validECRID(id)) && statusOK && echoOK
		// A tenant that explicitly contradicts the requested scope cannot
		// establish uniqueness or a successful result for a same-name cluster.
		result.rows = append(result.rows, eksClusterRow{name: name, id: id, status: status, attempt: attempt, scoped: valid && eksTenantMatches(obj, attrs, tenant)})
	}
	return result, true
}

func eksOptionalScalar(row map[string]json.RawMessage, key string) (string, bool) {
	raw, exists := row[key]
	if !exists || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", true
	}
	return ecrScalar(raw)
}

// Handle both the raw gateway {data:...} response and the original
// sendRuntime() transport envelope {code:200,data:{data:...}}.
func eksResponsePayload(raw []byte) (json.RawMessage, bool) {
	row, ok := ecrObject(raw)
	if !ok {
		return nil, false
	}
	if !eksEnvelopeOK(row) {
		return nil, false
	}
	data, ok := row["data"]
	if !ok || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, false
	}
	if wrapped, ok := ecrObject(data); ok {
		if !eksEnvelopeOK(wrapped) {
			return nil, false
		}
		if inner, has := wrapped["data"]; has {
			if bytes.Equal(bytes.TrimSpace(inner), []byte("null")) {
				return nil, false
			}
			return inner, true
		}
	}
	return data, true
}

func eksEnvelopeOK(row map[string]json.RawMessage) bool {
	if raw, has := row["code"]; has {
		code, valid := ecrScalar(raw)
		if !valid || code != "200" {
			return false
		}
	}
	if ecrEnvelopeOutcome(row, false) != "" {
		return false
	}
	// This operation expects a complete collection; no continuation is sent
	// to a URL supplied in a response.
	for _, name := range []string{"next", "nextPage", "nextToken", "continue"} {
		if raw, has := row[name]; has && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			text, valid := ecrScalar(raw)
			if !valid || text != "" {
				return false
			}
		}
	}
	if more, present := row["hasMore"]; present && string(bytes.TrimSpace(more)) != "false" {
		return false
	}
	if raw, has := row["links"]; has {
		var links map[string]json.RawMessage
		if json.Unmarshal(raw, &links) != nil {
			return false
		}
		if next, has := links["next"]; has && string(bytes.TrimSpace(next)) != "null" && string(bytes.TrimSpace(next)) != `""` {
			return false
		}
	}
	return true
}

func eksRequestEcho(row, attrs map[string]json.RawMessage) (string, bool) {
	var selected string
	for _, part := range []map[string]json.RawMessage{row, attrs} {
		for k, raw := range part {
			switch strings.ToLower(k) {
			case "requestid", "request_id", "liveopsrequestid", "liveops_request_id":
				value, ok := ecrScalar(raw)
				if !ok || value == "" || selected != "" && selected != value {
					return "", false
				}
				selected = value
			}
		}
	}
	return selected, true
}
func eksTenantMatches(row, attrs map[string]json.RawMessage, h eksRuntimeTenant) bool {
	for _, part := range []map[string]json.RawMessage{row, attrs} {
		for k, raw := range part {
			var expected string
			switch strings.ToLower(k) {
			case "enterpriseid", "enterprise_id":
				expected = h.Enterprise
			case "accountid", "account_id":
				expected = h.Account
			case "benifitprojectid", "benefitprojectid", "benifitappid":
				expected = h.Benefit
			default:
				continue
			}
			if actual, ok := ecrScalar(raw); !ok || actual != expected {
				return false
			}
		}
	}
	return true
}

func (list eksRuntimeClusterList) unique(name string) (eksClusterRow, bool, bool) {
	var result eksClusterRow
	count := 0
	for _, row := range list.rows {
		if row.name == name {
			count++
			result = row
		}
	}
	return result, count > 0, count == 1 && result.scoped
}

func (site *eksRuntimeSite) attemptBinding(p EKSPlan, actor, attempt string) string {
	// encoding/json sorts map keys. Any change of submitted business values,
	// actor, attempt or registered gateway invalidates a recovered acknowledgement.
	plan, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(plan)
	return resourceNetworkID("eks-gateway-attempt-v1", site.binding, actor, attempt, hex.EncodeToString(digest[:]))
}

// Stored in the sealed attempt, never reconstructed from public job fields.
// When the POST response was lost, the list must independently echo the attempt.
type eksRuntimeAck struct {
	Binding      string `json:"binding"`
	Acknowledged bool   `json:"acknowledged"`
	ExpectedID   string `json:"expectedId,omitempty"`
}

func (site *eksRuntimeSite) evaluate(list eksRuntimeClusterList, p EKSPlan, actor, attempt string, ack eksRuntimeAck) CSBStackReceipt {
	unresolved := CSBStackReceipt{Outcome: CSBStackUnknown}
	if !site.allowed(p, actor, attempt) || ack.Binding == "" || ack.Binding != site.attemptBinding(p, actor, attempt) {
		return unresolved
	}
	row, found, unique := list.unique(p["clusterName"])
	if !found {
		return CSBStackReceipt{Outcome: CSBStackWaiting}
	}
	if !unique || row.attempt != "" && row.attempt != attempt || !ack.Acknowledged && row.attempt != attempt || ack.ExpectedID != "" && row.id != ack.ExpectedID {
		return unresolved
	}
	switch row.status {
	case "2":
		if !validECRID(row.id) || row.id == attempt || site.privateRemote(row.id) {
			return unresolved
		}
		return CSBStackReceipt{Outcome: CSBStackSucceeded, Terminal: true, ID: row.id, Status: "2"}
	case "4":
		return CSBStackReceipt{Outcome: CSBStackFailed, Terminal: true, Status: "4"}
	default:
		return CSBStackReceipt{Outcome: CSBStackWaiting, Status: "running"}
	}
}

// Return both original outputs together, after site identity and the terminal
// cluster ID have been established. The worker can commit them atomically.
func (site *eksRuntimeSite) terminalOutputs(p EKSPlan, key, actor, attempt string, ack eksRuntimeAck, receipt CSBStackReceipt) (map[string]string, bool) {
	if !site.allowed(p, actor, attempt) || ack.Binding != site.attemptBinding(p, actor, attempt) || receipt.Outcome != CSBStackSucceeded || !receipt.Terminal || receipt.Status != "2" ||
		!validECRID(receipt.ID) || site.privateRemote(receipt.ID) || receipt.ID == attempt || (ack.ExpectedID != "" && receipt.ID != ack.ExpectedID) ||
		validateEKSOutput(document{"outParam": key}) != nil {
		return nil, false
	}
	hdr, err := json.Marshal(p.runtimeTenant().hic(false))
	if err != nil {
		return nil, false
	}
	values := map[string]string{key: receipt.ID}
	values[eksHeaderOutput] = string(hdr)
	return values, true
}
