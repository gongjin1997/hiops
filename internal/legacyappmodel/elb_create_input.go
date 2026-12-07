package legacyappmodel

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

type ELBCreateInput struct {
	TaskID    string              `json:"taskId"`
	OutParam  string              `json:"outParam"`
	Listeners []ELBCreateListener `json:"listeners"`
	Backends  []ELBCreateBackend  `json:"backends"`
}

type ELBCreateBackend struct {
	HostName string `json:"hostName"`
	IP       string `json:"ip"`
}

type ELBCreateListener struct {
	Name                  string `json:"name"`
	ListenerPort          int    `json:"listenerPort"`
	Protocol              string `json:"protocol"`
	TimeOut               int    `json:"timeOut,omitempty"`
	BackendPort           int    `json:"backendPort"`
	Algorithm             string `json:"algorithm"`
	SessionStickyType     string `json:"sessionStickyType"`
	HealthCheckType       string `json:"healthCheckType,omitempty"`
	HealthCheckTimeOut    int    `json:"healthCheckTimeOut,omitempty"`
	HealthCheckDelay      int    `json:"healthCheckDelay,omitempty"`
	HealthCheckMaxRetries int    `json:"healthCheckMaxRetries,omitempty"`
	HealthCheckURL        string `json:"healthCheckUrl,omitempty"`
	HealthCheckPort       int    `json:"healthCheckPort,omitempty"`
}

var elbCreateOutputName = regexp.MustCompile(`^[\w.-]{1,128}$`)

func elbCreateListenerRows(raw any) ([]document, bool) {
	if encoded, ok := raw.(string); ok {
		if len(encoded) > 1<<18 || json.Unmarshal([]byte(encoded), &raw) != nil {
			return nil, false
		}
	}
	return cloudELBObjects(raw)
}

func validateELBCreateStep(step document) error {
	hosts := step.string("relatedEc2")
	if len(hosts) == 0 || len(hosts) > 16384 || elbHostToken.ReplaceAllString(hosts, "") != "" ||
		!elbCreateOutputName.MatchString(step.string("outParam")) {
		return errELBCreateInput
	}
	_, err := readELBCreateListeners(step["listeners"], true)
	return err
}

func parseELBCreateListeners(raw any) ([]ELBCreateListener, error) {
	return readELBCreateListeners(raw, false)
}

func readELBCreateListeners(raw any, template bool) ([]ELBCreateListener, error) {
	rows, ok := elbCreateListenerRows(raw)
	if !ok || len(rows) > 128 {
		return nil, errELBCreateInput
	}
	names := make(map[string]bool, len(rows))
	result := make([]ELBCreateListener, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			return nil, errELBCreateInput
		}
		listener, ok := readELBCreateListener(row, template)
		if !ok || names[listener.Name] {
			return nil, errELBCreateInput
		}
		names[listener.Name] = true
		result = append(result, listener)
	}
	return result, nil
}

func readELBCreateListener(row document, template bool) (ELBCreateListener, bool) {
	var listener ELBCreateListener
	isReference := func(value string) bool {
		return template && value != "" && controlVariable.FindString(value) == value
	}
	stringFields := []struct {
		key      string
		value    *string
		required bool
		allowed  []string
	}{
		{"name", &listener.Name, true, nil},
		{"protocol", &listener.Protocol, true, []string{"tcp"}},
		{"algorithm", &listener.Algorithm, true, []string{"1", "4"}},
		{"sessionStickyType", &listener.SessionStickyType, true, []string{"1"}},
		{"healthCheckType", &listener.HealthCheckType, false, []string{"1", "3"}},
		{"healthCheckUrl", &listener.HealthCheckURL, false, nil},
	}
	for _, field := range stringFields {
		value := row.string(field.key)
		if row[field.key] != nil && value == "" && row[field.key] != "" ||
			field.required && strings.TrimSpace(value) == "" {
			return listener, false
		}
		*field.value = value
		if value != "" && !isReference(value) && len(field.allowed) != 0 && !slices.Contains(field.allowed, value) {
			return listener, false
		}
	}
	// The original healthCheckUrl field has no CustomValidate annotation
	// and is interpolated before dispatch, including mixed literal text.
	healthPathTemplate := template && len(listener.HealthCheckURL) <= 2048 && controlVariable.MatchString(listener.HealthCheckURL)
	if !isReference(listener.Name) && !validELBCreateListenerName(listener.Name) ||
		!validELBCreateHealthPath(listener.HealthCheckURL) && !healthPathTemplate {
		return listener, false
	}
	numericFields := []struct {
		key      string
		value    *int
		min, max int
		required bool
	}{
		{"listenerPort", &listener.ListenerPort, 1, 65535, true},
		{"backendPort", &listener.BackendPort, 1, 65535, !template},
		{"timeOut", &listener.TimeOut, 60, 3600, false},
		{"healthCheckTimeOut", &listener.HealthCheckTimeOut, 1, 50, false},
		{"healthCheckDelay", &listener.HealthCheckDelay, 1, 50, false},
		{"healthCheckMaxRetries", &listener.HealthCheckMaxRetries, 1, 10, false},
		{"healthCheckPort", &listener.HealthCheckPort, 1, 65535, false},
	}
	for _, field := range numericFields {
		raw := row[field.key]
		if !field.required && (raw == nil || raw == "") || isReference(row.string(field.key)) {
			continue
		}
		number, ok := cloudELBInteger(raw, field.max)
		if !ok || number < field.min {
			return listener, false
		}
		*field.value = number
	}
	return listener, true
}

func validELBCreateListenerName(name string) bool {
	length := len(utf16.Encode([]rune(name)))
	return length >= 6 && length <= 32 && strings.TrimSpace(name) != "" && strings.IndexFunc(name, unicode.IsControl) < 0
}

func validELBCreateHealthPath(value string) bool {
	// The supplier probes the registered backends. A path cannot introduce a new destination.
	return value == "" || len(value) <= 2048 && strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") &&
		!strings.Contains(value, "\\") && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validateResolvedELBCreate(in ELBCreateInput, cidrs []string) error {
	if in.TaskID == "" || len(in.TaskID) > 128 || !elbCreateOutputName.MatchString(in.OutParam) ||
		in.Listeners == nil || len(in.Listeners) > 128 || len(in.Backends) == 0 || len(in.Backends) > 128 {
		return errELBCreateInput
	}
	names := make(map[string]bool, len(in.Listeners))
	for _, l := range in.Listeners {
		if !validELBCreateListenerName(l.Name) || names[l.Name] ||
			l.ListenerPort < 1 || l.ListenerPort > 65535 || l.BackendPort < 1 || l.BackendPort > 65535 ||
			l.Protocol != "tcp" || l.Algorithm != "1" && l.Algorithm != "4" || l.SessionStickyType != "1" ||
			l.HealthCheckType != "" && l.HealthCheckType != "1" && l.HealthCheckType != "3" ||
			!elbCreateOptionalRange(l.TimeOut, 60, 3600) || !elbCreateOptionalRange(l.HealthCheckTimeOut, 1, 50) ||
			!elbCreateOptionalRange(l.HealthCheckDelay, 1, 50) || !elbCreateOptionalRange(l.HealthCheckMaxRetries, 1, 10) ||
			!elbCreateOptionalRange(l.HealthCheckPort, 1, 65535) || !validELBCreateHealthPath(l.HealthCheckURL) {
			return errELBCreateInput
		}
		names[l.Name] = true
	}
	prefixes := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		prefixes[i], _ = netip.ParsePrefix(cidr)
	}
	backends := make(map[string]bool, len(in.Backends))
	for _, backend := range in.Backends {
		addr, err := netip.ParseAddr(backend.IP)
		if !cloudELBName.MatchString(backend.HostName) || backends[backend.HostName] || err != nil ||
			addr.Zone() != "" || addr.Is4In6() || !addr.IsGlobalUnicast() ||
			!slices.ContainsFunc(prefixes, func(prefix netip.Prefix) bool { return prefix.Contains(addr) }) {
			return errELBCreateScope
		}
		backends[backend.HostName] = true
	}
	return nil
}

func elbCreateOptionalRange(value, min, max int) bool {
	return value == 0 || value >= min && value <= max
}

func (l ELBCreateListener) wireAttributes() document {
	out := document{"name": l.Name, "listenerPort": l.ListenerPort, "protocol": l.Protocol,
		"algorithm": l.Algorithm, "sessionStickyType": l.SessionStickyType, "responseCode": "200"}
	if l.TimeOut != 0 {
		out["timeOut"] = strconv.Itoa(l.TimeOut)
	}
	if l.HealthCheckType != "" {
		out["healthCheckType"] = l.HealthCheckType
	}
	if l.HealthCheckDelay != 0 {
		out["delay"] = l.HealthCheckDelay
	}
	if l.HealthCheckURL != "" {
		out["healthCheckURL"] = l.HealthCheckURL
	}
	if l.HealthCheckPort != 0 {
		out["healthCheckPort"] = strconv.Itoa(l.HealthCheckPort)
	}
	return out
}
