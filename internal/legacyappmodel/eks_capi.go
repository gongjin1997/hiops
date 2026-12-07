package legacyappmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// EKSCAPIConfig is trusted environment registration. ClusterClass and each
// worker class refer to objects already administered at this management site.
// Register scalar defaults explicitly when a ClusterClass injects variables.
type EKSCAPIConfig struct {
	URL                  string                           `json:"url"`
	Namespace            string                           `json:"namespace"`
	ClusterClass         string                           `json:"clusterClass"`
	Version              string                           `json:"version"`
	BearerToken          string                           `json:"bearerToken"`
	CAPEM                string                           `json:"caPEM,omitempty"`
	TimeoutSeconds       int                              `json:"timeoutSeconds,omitempty"`
	PlanConstants        map[string]string                `json:"planConstants,omitempty"`
	PlanAbsent           []string                         `json:"planAbsent,omitempty"`
	VariableMappings     map[string]EKSCAPIVariable       `json:"variableMappings,omitempty"`
	StaticVariables      map[string]EKSCAPIStaticVariable `json:"staticVariables,omitempty"`
	ControlPlaneReplicas int32                            `json:"controlPlaneReplicas"`
	Workers              []EKSCAPIWorker                  `json:"workers,omitempty"`
	PodCIDRs             []string                         `json:"podCIDRs,omitempty"`
	ServiceCIDRs         []string                         `json:"serviceCIDRs,omitempty"`
	ServiceDomain        string                           `json:"serviceDomain,omitempty"`
}

// EKSCAPIVariable maps a closed set of original plan values to typed values in
// an approved ClusterClass variable. It never interpolates text into a template.
type EKSCAPIVariable struct {
	Name   string            `json:"name"`
	Type   string            `json:"type"`
	Values map[string]string `json:"values"`
}

type EKSCAPIStaticVariable struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type EKSCAPIWorker struct {
	Name             string `json:"name"`
	Class            string `json:"class"`
	Replicas         int32  `json:"replicas"`
	ReplicasFromPlan bool   `json:"replicasFromPlan,omitempty"`
	MaxReplicas      int32  `json:"maxReplicas,omitempty"`
}

type eksCAPI struct {
	*componentKube
	cfg              EKSCAPIConfig
	static           map[string]json.RawMessage
	variables        map[string]map[string]json.RawMessage
	dynamicWorkers   int32
	registrationHash string
}

const (
	eksCAPIAPIVersion = "cluster.x-k8s.io/v1beta2"
	eksCAPIAttemptKey = "liveops.io/eks-attempt"
	eksCAPISpecKey    = "liveops.io/eks-spec"
	eksCAPIDescKey    = "liveops.io/eks-description"
	eksCAPICreatorKey = "liveops.io/eks-created-by"
)

var (
	errEKSCAPIConfig  = modelError("Cluster API EKS 站点登记无效")
	errEKSCAPIPlan    = modelError("原 EKS 计划与 Cluster API 站点登记不符")
	errEKSCAPIRead    = modelError("无法核对已登记 Cluster API 站点的集群回执")
	eksCAPIRelease    = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:[+-][A-Za-z0-9]+(?:[.+-][A-Za-z0-9]+)*)?$`)
	eksCAPIToken      = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)
	eksCAPIVarName    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,255}$`)
	eksCAPIWorkerKind = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,255}$`)
)

// Field policy lives here so changes to the legacy DTO cannot silently drop a
// provider decision. The three fields embedded in Kubernetes metadata are
// marked false because they do not also require a mapping or a fixed value.
var eksCAPIPlanFields = map[string]bool{
	"appid": true, "enterpriseid": true, "accountid": true, "benifitAppid": true,
	"category": true, "clusterName": false, "clusterDesc": false, "clusterType": true,
	"envCode": true, "regionCode": true, "azCode": true, "securityAreaCode": true,
	"isSupportStorage": true, "buyNum": true, "flavorName": true, "flavor": true,
	"bizTypeCode": true, "rootVolumeType": true, "dataVolumeType": true,
	"networkType": true, "mode": true, "kubeProxyMode": true, "cpuManagerPolicy": true, "createdBy": false,
}

func newEKSCAPI(cfg EKSCAPIConfig) (*eksCAPI, error) {
	apiURL, err := url.Parse(cfg.URL)
	if err != nil || apiURL.RawPath != "" || !eksCAPIToken.MatchString(cfg.BearerToken) ||
		!eksCAPISubdomain(cfg.ClusterClass) || len(cfg.Version) > 256 || !eksCAPIRelease.MatchString(cfg.Version) ||
		cfg.TimeoutSeconds < 0 || cfg.TimeoutSeconds > 60 || cfg.ControlPlaneReplicas < 1 || len(cfg.Workers) > 64 ||
		len(cfg.StaticVariables) > 128 || !eksCAPICIDRs(cfg.PodCIDRs) || !eksCAPICIDRs(cfg.ServiceCIDRs) ||
		cfg.ServiceDomain != "" && !eksCAPISubdomain(cfg.ServiceDomain) {
		return nil, errEKSCAPIConfig
	}
	if _, err := url.ParseRequestURI(cfg.URL); err != nil {
		return nil, errEKSCAPIConfig
	}
	common, err := newComponentKube(ComponentKubeConfig{
		Endpoint: cfg.URL, Authorization: "Bearer " + cfg.BearerToken, Namespace: cfg.Namespace, CAPEM: cfg.CAPEM,
	}, nil)
	if err != nil {
		return nil, errEKSCAPIConfig
	}
	if cfg.TimeoutSeconds != 0 {
		common.client.Timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
	}
	seenNames := make(map[string]bool)
	var dynamicMax int32
	for _, w := range cfg.Workers {
		if !componentDNSLabel.MatchString(w.Name) || !eksCAPIWorkerKind.MatchString(w.Class) || seenNames[w.Name] || w.Replicas < 0 {
			return nil, errEKSCAPIConfig
		}
		if w.ReplicasFromPlan {
			if dynamicMax != 0 || w.Replicas != 0 || w.MaxReplicas < 1 {
				return nil, errEKSCAPIConfig
			}
			dynamicMax = w.MaxReplicas
		} else if w.MaxReplicas != 0 {
			return nil, errEKSCAPIConfig
		}
		seenNames[w.Name] = true
	}

	// Each original provider setting has exactly one declared disposition.
	fields, variableNames := make(map[string]bool), make(map[string]bool)
	fields["buyNum"] = dynamicMax != 0
	for _, key := range cfg.PlanAbsent {
		if required := eksCAPIPlanFields[key]; !required || fields[key] || key == "appid" || key == "enterpriseid" ||
			key == "accountid" || key == "benifitAppid" {
			return nil, fmt.Errorf("%w (planAbsent)", errEKSCAPIConfig)
		}
		fields[key] = true
	}
	for key, value := range cfg.PlanConstants {
		if _, known := eksCAPIPlanFields[key]; !known || key == "clusterName" || fields[key] || !eksCAPIText(value) {
			return nil, fmt.Errorf("%w (planConstants)", errEKSCAPIConfig)
		}
		fields[key] = true
	}
	variables := make(map[string]map[string]json.RawMessage, len(cfg.VariableMappings))
	for key, rule := range cfg.VariableMappings {
		if _, known := eksCAPIPlanFields[key]; !known || key == "clusterName" || fields[key] ||
			!eksCAPIVariableName(rule.Name) || variableNames[rule.Name] || len(rule.Values) == 0 || len(rule.Values) > 256 {
			return nil, fmt.Errorf("%w (variableMappings)", errEKSCAPIConfig)
		}
		values := make(map[string]json.RawMessage, len(rule.Values))
		for input, output := range rule.Values {
			value, ok := eksCAPIScalar(rule.Type, output)
			if !eksCAPIText(input) || !ok {
				return nil, fmt.Errorf("%w (%s)", errEKSCAPIConfig, key)
			}
			values[input] = value
		}
		variables[key] = values
		fields[key], variableNames[rule.Name] = true, true
	}
	for key, required := range eksCAPIPlanFields {
		if required && !fields[key] {
			return nil, fmt.Errorf("%w (%s)", errEKSCAPIConfig, key)
		}
	}
	static := make(map[string]json.RawMessage, len(cfg.StaticVariables))
	for key, rule := range cfg.StaticVariables {
		value, ok := eksCAPIScalar(rule.Type, rule.Value)
		if !eksCAPIVariableName(key) || variableNames[key] || !ok {
			return nil, fmt.Errorf("%w (staticVariables)", errEKSCAPIConfig)
		}
		static[key] = value
	}

	// Keep the final registration private to this adapter. Credentials can
	// rotate without changing the fingerprint of already-admitted work.
	cfg.URL, cfg.BearerToken, cfg.CAPEM, cfg.TimeoutSeconds = common.endpoint, "", "", 0
	cfg.PlanConstants = maps.Clone(cfg.PlanConstants)
	cfg.PlanAbsent = slices.Clone(cfg.PlanAbsent)
	slices.Sort(cfg.PlanAbsent)
	cfg.VariableMappings = maps.Clone(cfg.VariableMappings)
	for name, rule := range cfg.VariableMappings {
		rule.Values = maps.Clone(rule.Values)
		cfg.VariableMappings[name] = rule
	}
	cfg.StaticVariables = maps.Clone(cfg.StaticVariables)
	cfg.Workers = slices.Clone(cfg.Workers)
	cfg.PodCIDRs, cfg.ServiceCIDRs = slices.Clone(cfg.PodCIDRs), slices.Clone(cfg.ServiceCIDRs)
	slices.SortFunc(cfg.Workers, func(a, b EKSCAPIWorker) int { return strings.Compare(a.Name, b.Name) })
	configJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, errEKSCAPIConfig
	}
	return &eksCAPI{componentKube: common, cfg: cfg, static: static, variables: variables,
		dynamicWorkers: dynamicMax, registrationHash: eksCAPIDigest(configJSON)}, nil
}

func (k *eksCAPI) validate(plan EKSPlan) error {
	if !componentDNSLabel.MatchString(plan["clusterName"]) || plan["createdBy"] == "" {
		return errEKSCAPIPlan
	}
	for key, value := range plan {
		if _, known := eksCAPIPlanFields[key]; !known || !eksCAPIText(value) {
			return errEKSCAPIPlan
		}
	}
	for key, expected := range k.cfg.PlanConstants {
		if got, present := plan[key]; !present || got != expected {
			return fmt.Errorf("%w (%s)", errEKSCAPIPlan, key)
		}
	}
	for _, key := range k.cfg.PlanAbsent {
		if _, present := plan[key]; present {
			return fmt.Errorf("%w (%s)", errEKSCAPIPlan, key)
		}
	}
	for key, values := range k.variables {
		value, present := plan[key]
		if !present || values[value] == nil {
			return fmt.Errorf("%w (%s)", errEKSCAPIPlan, key)
		}
	}
	if k.dynamicWorkers != 0 {
		value := plan["buyNum"]
		replicas, err := strconv.ParseInt(value, 10, 32)
		if err != nil || value != strconv.FormatInt(replicas, 10) || replicas < 1 || replicas > int64(k.dynamicWorkers) {
			return fmt.Errorf("%w (buyNum)", errEKSCAPIPlan)
		}
	}
	return nil
}

func eksCAPIVariableName(s string) bool { return s != "builtin" && eksCAPIVarName.MatchString(s) }

func eksCAPIText(s string) bool {
	return len(s) <= 2048 && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func eksCAPIScalar(typ, value string) (json.RawMessage, bool) {
	switch typ {
	case "string":
		if eksCAPIText(value) {
			raw, _ := json.Marshal(value)
			return raw, true
		}
	case "integer":
		if n, err := strconv.ParseInt(value, 10, 64); err == nil && strconv.FormatInt(n, 10) == value {
			return json.RawMessage(value), true
		}
	case "boolean":
		if value == "true" || value == "false" {
			return json.RawMessage(value), true
		}
	}
	return nil, false
}

func eksCAPISubdomain(value string) bool {
	if len(value) > 253 {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if !componentDNSLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func eksCAPICIDRs(values []string) bool {
	if len(values) > 100 {
		return false
	}
	seen := make(map[netip.Prefix]bool, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix != prefix.Masked() || seen[prefix] {
			return false
		}
		seen[prefix] = true
	}
	return true
}

func eksCAPIDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
