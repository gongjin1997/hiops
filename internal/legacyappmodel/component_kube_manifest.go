package legacyappmodel

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const componentServiceAPIVersion = "v1"
const componentWorkloadAPIVersion = "apps/v1"
const componentPodLabelKey = "liveops.io/component-instance"
const componentDescription = "liveops.io/component-description"

var componentWorkloadName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,44}[a-z0-9]$`)

type componentKubeManifest struct {
	collection, name, kind string
	spec                   document
}

func componentKubeInt(value *int, fallback int) int {
	if value == nil {
		return fallback
	}
	return *value
}

func (k *componentKube) validate(spec ComponentSpec) error {
	if !componentWorkloadName.MatchString(spec.Name) || spec.Instances < 1 || spec.Instances > 10 ||
		(spec.Type != "deployment" && spec.Type != "statefulSet") ||
		(spec.ServiceStatus != "enable" && spec.ServiceStatus != "disable") ||
		!validComponentImage(spec.ImageName, true) {
		return errComponentKubeSpec
	}
	approved := len(k.imagePrefixes) == 0
	for _, prefix := range k.imagePrefixes {
		if strings.HasPrefix(spec.ImageName, prefix) {
			approved = true
		}
	}
	if !approved {
		return errComponentKubeSpec
	}
	if spec.Description != nil && (!utf8.ValidString(*spec.Description) || len(utf16.Encode([]rune(*spec.Description))) > 64) {
		return errComponentKubeSpec
	}
	cpu := componentCPUMilli(spec)
	memory, ready := componentKubeInt(spec.Memory, 100), componentKubeInt(spec.MinReadySeconds, 0)
	surge, unavailable := componentKubeInt(spec.MaxSurge, 1), componentKubeInt(spec.MaxUnavailable, 1)
	if cpu < 1 || memory < 1 || memory > math.MaxInt32 || ready < 0 || ready >= math.MaxInt32 ||
		surge < 1 || surge > math.MaxInt32 || unavailable < 1 || unavailable > math.MaxInt32 ||
		spec.Type == "statefulSet" && (surge != 1 || unavailable != 1) {
		return errComponentKubeSpec
	}
	if spec.ServiceStatus == "enable" {
		switch kind := k.releaseServiceType(spec); kind {
		case "ClusterIP":
			if len(k.serviceTypes) != 0 && !slices.Contains(k.serviceTypes, "ClusterIP") {
				return errComponentKubeSpec
			}
		case "NodePort", "LoadBalancer":
			if len(k.ports) == 0 || !slices.Contains(k.serviceTypes, kind) {
				return errComponentKubeSpec
			}
		default:
			return errComponentKubeSpec
		}
		if len(k.ports) == 0 && spec.ServiceType != nil && *spec.ServiceType != "" && *spec.ServiceType != "Headless" {
			// Kubernetes accepts a no-port headless service. A user who
			// explicitly selected ClusterIP needs a real assigned port.
			return errComponentKubeSpec
		}
	}
	return nil
}

func componentCPUMilli(spec ComponentSpec) int64 {
	if spec.CPU == nil {
		return 100
	}
	cpu := *spec.CPU
	scaled := cpu * 1000
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled < 1 || scaled >= math.MaxInt64 {
		return 0
	}
	// Interpret the shortest decimal representation of the original JSON
	// number, avoiding fractional milli-CPU caused by binary arithmetic.
	decimal := strconv.FormatFloat(cpu, 'f', -1, 64)
	cores, fraction, _ := strings.Cut(decimal, ".")
	if len(fraction) > 3 {
		return 0
	}
	milli, err := strconv.ParseInt(cores+fraction+strings.Repeat("0", 3-len(fraction)), 10, 64)
	if err != nil {
		return 0
	}
	return milli
}

func (k *componentKube) releaseServiceType(spec ComponentSpec) string {
	if spec.ServiceType == nil || *spec.ServiceType == "" || *spec.ServiceType == "Headless" {
		return "ClusterIP"
	}
	return *spec.ServiceType
}

func (k *componentKube) workload(spec ComponentSpec, attempt string) componentKubeManifest {
	container := document{
		"name": "component", "image": spec.ImageName, "imagePullPolicy": "IfNotPresent",
		"resources": document{"requests": document{
			"cpu": strconv.FormatInt(componentCPUMilli(spec), 10) + "m", "memory": strconv.Itoa(componentKubeInt(spec.Memory, 100)) + "Mi",
		}},
		"securityContext": document{
			"allowPrivilegeEscalation": false, "capabilities": document{"drop": []any{"ALL"}},
		},
	}
	ports := make([]any, 0, len(k.ports))
	if spec.ServiceStatus == "enable" {
		for _, port := range k.ports {
			ports = append(ports, document{"name": port.Name, "containerPort": port.TargetPort, "protocol": port.Protocol})
		}
	}
	if len(ports) != 0 {
		container["ports"] = ports
	}
	labels := componentLabels(spec.Name, attempt)
	selector := document{componentPodLabelKey: labels[componentPodLabelKey]}
	pod := document{
		"automountServiceAccountToken": false,
		"securityContext":              document{"runAsNonRoot": true, "seccompProfile": document{"type": "RuntimeDefault"}},
		"containers":                   []any{container}, "enableServiceLinks": false,
	}
	body := document{
		"replicas": spec.Instances, "minReadySeconds": componentKubeInt(spec.MinReadySeconds, 0),
		"selector": document{"matchLabels": selector}, "template": document{"metadata": document{"labels": labels}, "spec": pod},
	}
	base := "/apis/apps/v1/namespaces/" + k.namespace
	if spec.Type == "statefulSet" {
		body["serviceName"] = spec.Name + "-headless"
		body["updateStrategy"] = document{"type": "RollingUpdate", "rollingUpdate": document{"partition": 0}}
		body["podManagementPolicy"] = "OrderedReady"
		return componentKubeManifest{base + "/statefulsets", spec.Name, "StatefulSet", body}
	}
	body["strategy"] = document{"type": "RollingUpdate", "rollingUpdate": document{
		"maxSurge": componentKubeInt(spec.MaxSurge, 1), "maxUnavailable": componentKubeInt(spec.MaxUnavailable, 1),
	}}
	// Kubernetes requires the progress deadline to exceed minReadySeconds.
	if ready := componentKubeInt(spec.MinReadySeconds, 0); ready >= 600 {
		body["progressDeadlineSeconds"] = ready + 1
	}
	return componentKubeManifest{base + "/deployments", spec.Name, "Deployment", body}
}

func componentLabels(name, attempt string) document {
	return document{componentNameKey: name, componentPodLabelKey: attempt}
}

func (k *componentKube) services(spec ComponentSpec, attempt string) []componentKubeManifest {
	var out []componentKubeManifest
	makeService := func(name, kind string, headless, ports bool) componentKubeManifest {
		service := document{"selector": document{componentPodLabelKey: attempt}, "type": kind}
		if headless {
			service["clusterIP"] = "None"
			service["publishNotReadyAddresses"] = true
		}
		if ports && len(k.ports) != 0 {
			list := make([]any, 0, len(k.ports))
			for _, port := range k.ports {
				list = append(list, document{"name": port.Name, "protocol": port.Protocol, "port": port.Port, "targetPort": port.TargetPort})
			}
			service["ports"] = list
		}
		return componentKubeManifest{"/api/v1/namespaces/" + k.namespace + "/services", name, "Service", service}
	}
	if spec.Type == "statefulSet" {
		out = append(out, makeService(spec.Name+"-headless", "ClusterIP", true, false))
	}
	if spec.ServiceStatus == "enable" {
		headless := len(k.ports) == 0 || spec.ServiceType != nil && *spec.ServiceType == "Headless"
		out = append(out, makeService(spec.Name, k.releaseServiceType(spec), headless, true))
	}
	return out
}

func (k *componentKube) manifest(expected componentKubeManifest, spec ComponentSpec, attempt string, owner document) document {
	encoded, _ := json.Marshal(expected.spec)
	annotations := document{componentAttemptKey: attempt, componentSpecKey: csbStackHash(string(encoded))}
	if spec.Description != nil {
		annotations[componentDescription] = *spec.Description
	}
	metadata := document{
		"name": expected.name, "namespace": k.namespace,
		"annotations": annotations, "labels": componentLabels(spec.Name, attempt),
	}
	version := componentWorkloadAPIVersion
	if owner != nil {
		version = componentServiceAPIVersion
		metadata["ownerReferences"] = []any{owner}
	}
	return document{"apiVersion": version, "kind": expected.kind, "metadata": metadata, "spec": expected.spec}
}
