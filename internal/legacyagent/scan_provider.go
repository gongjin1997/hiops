package legacyagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// RoleScanConfig names the three status operations of this site's Runtime.
type RoleScanConfig struct {
	AgentKey  string `json:"agentKey"`
	MasterKey string `json:"masterKey"`
	RouterKey string `json:"routerKey"`
}

func validateRoleScanConfig(config HeartbeatProviderConfig) error {
	scan := config.RoleScan
	if scan == nil {
		return nil
	}
	used := map[string]bool{
		config.AgentKey: true, config.RouterKey: true, config.ReportKey: true,
		config.LoginKey: true, config.Token: true,
	}
	if config.RoleRuntime != nil {
		used[config.RoleRuntime.StartKey] = true
		used[config.RoleRuntime.StopKey] = true
		for _, key := range []string{config.RoleRuntime.InstallKey, config.RoleRuntime.UpgradeKey, config.RoleRuntime.UninstallKey} {
			if key != "" {
				used[key] = true
			}
		}
	}
	count := 0
	for _, key := range []string{scan.AgentKey, scan.MasterKey, scan.RouterKey} {
		if key == "" {
			continue
		}
		if used[key] || !heartbeatHeader(key) {
			return errors.New("invalid role scan operation configuration")
		}
		used[key] = true
		count++
	}
	if count == 0 {
		return errors.New("invalid role scan operation configuration")
	}
	return nil
}

func (p *HeartbeatProvider) scanOperation(kind string) string {
	if p == nil || p.config.RoleScan == nil {
		return ""
	}
	switch kind {
	case "agent":
		return p.config.RoleScan.AgentKey
	case "master":
		return p.config.RoleScan.MasterKey
	case "router":
		return p.config.RoleScan.RouterKey
	}
	return ""
}

func (p *HeartbeatProvider) requestScan(ctx context.Context, kind, actor string, input any) (int, []byte, error) {
	key := p.scanOperation(kind)
	if key == "" || !heartbeatHeader(actor) {
		return 0, nil, errHeartbeatRejected
	}
	body, err := json.Marshal(input)
	if err != nil {
		return 0, nil, errHeartbeatInvalid
	}
	token, err := p.credential(ctx, actor, "")
	if err != nil {
		return 0, nil, err
	}
	status, payload, err := p.request(ctx, key, actor, token, body)
	if err == nil && status == http.StatusUnauthorized && p.config.LoginKey != "" {
		token, err = p.credential(ctx, actor, token)
		if err != nil {
			return status, nil, err
		}
		return p.request(ctx, key, actor, token, body)
	}
	return status, payload, err
}

type scanSiteResult struct {
	states map[string]int
	failed bool
}

func (p *HeartbeatProvider) scanSiteAgents(ctx context.Context, actor string, names []string) scanSiteResult {
	result := scanSiteResult{states: map[string]int{}}
	status, payload, err := p.requestScan(ctx, "agent", actor, doc{"agents": names})
	if err != nil || status != http.StatusOK {
		result.failed = true
		return result
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(payload, &envelope) != nil {
		result.failed = true
		return result
	}
	decoder := json.NewDecoder(bytes.NewReader(envelope.Data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		result.failed = true
		return result
	}
	seen := map[string]bool{}
	for decoder.More() {
		key, keyErr := decoder.Token()
		var raw json.RawMessage
		if keyErr != nil || decoder.Decode(&raw) != nil {
			return scanSiteResult{failed: true}
		}
		name := key.(string)
		if seen[name] {
			delete(result.states, name)
			continue
		}
		seen[name] = true
		if state, ok := scanSiteState(raw); ok {
			result.states[name] = state
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return scanSiteResult{failed: true}
	}
	for _, name := range names {
		if _, ok := result.states[name]; !ok {
			result.failed = true
		}
	}
	return result
}

func (p *HeartbeatProvider) scanSiteRole(ctx context.Context, kind, actor, name string) (int, bool) {
	status, payload, err := p.requestScan(ctx, kind, actor, doc{"routerName": name})
	// SendHttpRequstUtil yields code 201 for a transport failure, and
	// PlatformService writes abnormal for any non-200 HTTP response.
	if ctx.Err() != nil {
		return 0, false
	}
	if errors.Is(err, errHeartbeatInvalid) && status == 0 {
		return 0, false
	}
	if status != http.StatusOK {
		if status == 0 && errors.Is(err, errHeartbeatRejected) {
			return 0, false
		}
		return 1, true
	}
	var envelope *struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(payload, &envelope) != nil {
		return 0, false
	}
	if envelope == nil {
		return 1, true
	}
	return scanSiteState(envelope.Data)
}

func scanSiteState(raw json.RawMessage) (int, bool) {
	// These are explicit values accepted by the released FastJSON boolean
	// reader. In particular a missing/null value cannot establish a state.
	value := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &value) != nil {
			return 0, false
		}
		value = strings.ToLower(value)
	}
	switch value {
	case "true", "1":
		return 0, true
	case "false", "0":
		return 1, true
	default:
		return 0, false
	}
}
