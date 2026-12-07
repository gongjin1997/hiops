package legacyappmodel

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
)

func (k *componentKube) submit(ctx context.Context, spec ComponentSpec, attempt string, before func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	if err := k.validate(spec); err != nil {
		return notSent, err
	}
	if !validXACAttempt(attempt) || before == nil {
		return notSent, errComponentKubeSpec
	}
	if err := ctx.Err(); err != nil {
		return notSent, err
	}
	workload := k.workload(spec, attempt)
	body := k.manifest(workload, spec, attempt, nil)
	allowed, err := before(ctx)
	if err != nil || !allowed {
		return notSent, err
	}
	out, status := k.request(ctx, http.MethodPost, workload.collection, "", body, http.StatusCreated)
	switch {
	case status == http.StatusConflict:
		// A precisely named existing object is not assigned to this write.
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true, Status: "workload-conflict"}, nil
	case componentKubeDenied(status):
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true, Status: "workload-rejected"}, nil
	case status == http.StatusCreated:
		if id, valid := k.match(out, body, ""); valid {
			return CSBStackReceipt{Outcome: CSBStackAccepted, ID: id}, nil
		}
	}
	return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
}

func (k *componentKube) recover(ctx context.Context, spec ComponentSpec, attempt string) (id string, ok bool, err error) {
	if err := k.validate(spec); err != nil || !validXACAttempt(attempt) {
		return "", false, errComponentKubeSpec
	}
	workload := k.workload(spec, attempt)
	out, status := k.request(ctx, http.MethodGet, workload.collection, workload.name, nil, http.StatusOK)
	if status == http.StatusNotFound {
		return "", false, nil
	}
	if status != http.StatusOK {
		return "", false, errComponentKubeRead
	}
	id, ok = k.match(out, k.manifest(workload, spec, attempt, nil), "")
	return id, ok, nil
}

func (k *componentKube) observe(ctx context.Context, spec ComponentSpec, attempt, id string, knownServices map[string]string,
	beforeCreateService func(context.Context, string) (bool, error)) (CSBStackReceipt, error) {
	if err := k.validate(spec); err != nil || !validXACAttempt(attempt) || !componentUID.MatchString(id) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errComponentKubeSpec
	}
	receipt := CSBStackReceipt{Outcome: CSBStackWaiting, ID: id}
	failed := func(reason string) (CSBStackReceipt, error) {
		receipt.Outcome, receipt.Terminal, receipt.Status = CSBStackFailed, true, reason
		return receipt, nil
	}
	readFailure := func(reason string, status int) (CSBStackReceipt, error) {
		if componentKubeDenied(status) && status != http.StatusNotFound {
			receipt.Status = reason
			receipt.Outcome = CSBStackRejected
			// A permission denial cannot certify the remote workload failed.
			return receipt, nil
		}
		receipt.Outcome = CSBStackUnknown
		return receipt, nil
	}
	workload := k.workload(spec, attempt)
	out, status := k.request(ctx, http.MethodGet, workload.collection, workload.name, nil, http.StatusOK)
	switch status {
	case http.StatusOK:
		if _, valid := k.match(out, k.manifest(workload, spec, attempt, nil), id); !valid {
			return failed("workload-identity-changed")
		}
	case http.StatusNotFound:
		return failed("workload-missing")
	default:
		return readFailure("workload-observation-rejected", status)
	}
	ready, exhausted := componentWorkloadReady(out, workload.kind, spec.Instances)
	if exhausted {
		return failed("workload-progress-deadline")
	}
	owner := document{
		"apiVersion": componentWorkloadAPIVersion, "kind": workload.kind,
		"name": workload.name, "uid": id, "controller": true,
	}
	services := k.services(spec, attempt)
	for name, prior := range knownServices {
		expected := false
		for _, s := range services {
			if s.name == name {
				expected = true
				break
			}
		}
		if !expected || !componentUID.MatchString(prior) {
			return failed("service-identity-changed")
		}
	}
	for _, s := range services {
		body := k.manifest(s, spec, attempt, owner)
		item, code := k.request(ctx, http.MethodGet, s.collection, s.name, nil, http.StatusOK)
		existing := knownServices[s.name]
		switch code {
		case http.StatusOK:
			uid, valid := k.match(item, body, existing)
			if !valid {
				return failed("service-identity-changed")
			}
			receipt.ComponentServices = recordComponentService(receipt.ComponentServices, s.name, uid)
		case http.StatusNotFound:
			if existing != "" {
				return failed("service-missing")
			}
			if beforeCreateService == nil {
				return receipt, nil
			}
			allowed, err := beforeCreateService(ctx, s.name)
			if !allowed || err != nil {
				return receipt, err
			}
			item, code = k.request(ctx, http.MethodPost, s.collection, "", body, http.StatusCreated)
			switch {
			case code == http.StatusCreated:
				uid, valid := k.match(item, body, "")
				if !valid {
					receipt.Outcome = CSBStackUnknown
					return receipt, nil
				}
				receipt.ComponentServices = recordComponentService(receipt.ComponentServices, s.name, uid)
			case code == http.StatusConflict:
				// The next observation may verify a Service created while a
				// response was lost, or reject an unrelated conflicting object.
				return receipt, nil
			case componentKubeDenied(code):
				return failed("service-create-rejected")
			default:
				receipt.Outcome = CSBStackUnknown
				return receipt, nil
			}
		default:
			return readFailure("service-observation-rejected", code)
		}
		ready = ready && componentServiceReady(item)
	}
	if ready && len(services) != 0 {
		// Workload and Service reads are independent. Recheck the exact
		// workload after the last Service handoff, in case deletion or a
		// different generation occurred while the Services were observed.
		current, code := k.request(ctx, http.MethodGet, workload.collection, workload.name, nil, http.StatusOK)
		switch code {
		case http.StatusOK:
			if _, valid := k.match(current, k.manifest(workload, spec, attempt, nil), id); !valid {
				return failed("workload-identity-changed")
			}
		case http.StatusNotFound:
			return failed("workload-missing")
		default:
			return readFailure("workload-observation-rejected", code)
		}
		if ready, exhausted = componentWorkloadReady(current, workload.kind, spec.Instances); exhausted {
			return failed("workload-progress-deadline")
		}
	}
	if ready {
		receipt.Outcome, receipt.Terminal, receipt.Status = CSBStackSucceeded, true, "4"
	} else {
		receipt.Status = "running"
	}
	return receipt, nil
}

func recordComponentService(known map[string]string, name, uid string) map[string]string {
	if known == nil {
		known = make(map[string]string)
	}
	known[name] = uid
	return known
}

func (k *componentKube) match(ident, expected document, priorUID string) (string, bool) {
	got, want := ident.componentObject("metadata"), expected.componentObject("metadata")
	id := got.string("uid")
	if ident.string("apiVersion") != expected.string("apiVersion") || ident.string("kind") != expected.string("kind") ||
		got.string("namespace") != k.namespace || got.string("name") != want.string("name") ||
		got["deletionTimestamp"] != nil || !componentUID.MatchString(id) || priorUID != "" && id != priorUID ||
		!componentContains(got.componentObject("annotations"), want.componentObject("annotations")) ||
		!componentContains(got.componentObject("labels"), want.componentObject("labels")) {
		return "", false
	}
	owners, wantedOwners := got.componentObjects("ownerReferences"), want.componentObjects("ownerReferences")
	if len(owners) != len(wantedOwners) || len(owners) > 0 && !componentContains(owners[0], wantedOwners[0]) {
		return "", false
	}
	actual, required := ident.componentObject("spec"), expected.componentObject("spec")
	kind := expected.string("kind")
	if _, present := actual["minReadySeconds"]; !present && (kind == "Deployment" || kind == "StatefulSet") && required["minReadySeconds"] == 0 && actual != nil {
		// The Kubernetes API omits this zero-valued apps/v1 field in
		// create and get responses. Keep the original manifest digest.
		actual = maps.Clone(actual)
		actual["minReadySeconds"] = 0
	}
	if !componentContains(actual, required) || !componentKubeFixedShape(kind, actual, required) {
		return "", false
	}
	return id, true
}

func componentKubeFixedShape(kind string, actual, required document) bool {
	if kind == "Service" {
		for _, forbidden := range []string{"externalIPs", "externalName", "loadBalancerIP", "loadBalancerClass", "loadBalancerSourceRanges"} {
			if !componentEmptyValue(actual[forbidden]) {
				return false
			}
		}
		return componentEqualDocument(actual.componentObject("selector"), required.componentObject("selector")) &&
			len(actual.componentObjects("ports")) == len(required.componentObjects("ports")) &&
			(actual.string("clusterIP") == "None") == (required.string("clusterIP") == "None")
	}
	if !componentEqualDocument(actual.componentObject("selector"), required.componentObject("selector")) || actual["paused"] == true ||
		!componentEmptyValue(actual["volumeClaimTemplates"]) {
		return false
	}
	pod := actual.componentObject("template").componentObject("spec")
	if len(pod.componentObjects("containers")) != 1 || pod.string("serviceAccountName") != "" && pod.string("serviceAccountName") != "default" {
		return false
	}
	for _, forbidden := range []string{"volumes", "initContainers", "ephemeralContainers", "hostNetwork", "hostPID", "hostIPC", "nodeName", "nodeSelector"} {
		if !componentEmptyValue(pod[forbidden]) {
			return false
		}
	}
	container := pod.componentObjects("containers")[0]
	for _, forbidden := range []string{"command", "args", "env", "envFrom", "volumeMounts", "volumeDevices"} {
		if !componentEmptyValue(container[forbidden]) {
			return false
		}
	}
	security := container.componentObject("securityContext")
	privileged := security["privileged"] == true
	return !privileged && componentEmptyValue(security.componentObject("capabilities")["add"])
}

func componentEmptyValue(raw any) bool {
	switch v := raw.(type) {
	case nil:
		return true
	case bool:
		return !v
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func componentContains(got, required any) bool {
	switch want := required.(type) {
	case document:
		values, ok := got.(map[string]any)
		if !ok {
			if v, typed := got.(document); typed {
				values = v
			} else {
				return false
			}
		}
		for key, child := range want {
			actual := values[key]
			if key == "cpu" && strings.HasSuffix(componentText(child), "m") {
				currentCPU, currentValid := componentQuantity(componentText(actual), true)
				wantedCPU, wantedValid := componentQuantity(componentText(child), true)
				if !currentValid || !wantedValid || currentCPU != wantedCPU {
					return false
				}
				continue
			}
			if key == "memory" && strings.HasSuffix(componentText(child), "Mi") {
				currentMemory, currentValid := componentQuantity(componentText(actual), false)
				wantedMemory, wantedValid := componentQuantity(componentText(child), false)
				if !currentValid || !wantedValid || currentMemory != wantedMemory {
					return false
				}
				continue
			}
			if !componentContains(actual, child) {
				return false
			}
		}
		return true
	case []any:
		values, ok := got.([]any)
		if !ok || len(values) != len(want) {
			return false
		}
		for i := range want {
			if !componentContains(values[i], want[i]) {
				return false
			}
		}
		return true
	case int:
		actual, valid := componentInteger(got)
		return valid && actual == int64(want)
	case map[string]any:
		return componentContains(got, document(want))
	default:
		return reflect.DeepEqual(got, required)
	}
}

func componentQuantity(value string, cpu bool) (int64, bool) {
	multiplier := int64(1)
	if cpu {
		if !strings.HasSuffix(value, "m") {
			multiplier = 1000
		}
		value = strings.TrimSuffix(value, "m")
	} else {
		index := strings.IndexAny(value, "KMGTPE")
		if index >= 0 {
			bit, valid := map[string]uint{"Ki": 10, "Mi": 20, "Gi": 30, "Ti": 40, "Pi": 50, "Ei": 60}[value[index:]]
			if !valid {
				return 0, false
			}
			value, multiplier = value[:index], 1<<bit
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 || n > math.MaxInt64/multiplier {
		return 0, false
	}
	return n * multiplier, true
}

func componentText(value any) string {
	text, _ := value.(string)
	return text
}

func componentEqualDocument(got, required document) bool {
	return len(got) == len(required) && componentContains(got, required)
}

func (d document) componentObject(key string) document {
	switch value := d[key].(type) {
	case document:
		return value
	case map[string]any:
		return value
	default:
		return nil
	}
}

func (d document) componentObjects(key string) []document {
	values, _ := d[key].([]any)
	result := make([]document, len(values))
	for i, value := range values {
		switch entry := value.(type) {
		case document:
			result[i] = entry
		case map[string]any:
			result[i] = entry
		}
	}
	return result
}

func componentInteger(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 || n >= math.MaxInt64 || math.Trunc(n) != n {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		value, err := n.Int64()
		return value, err == nil && value >= 0
	case int:
		return int64(n), n >= 0
	}
	return 0, false
}

func componentWorkloadReady(result document, kind string, desired int) (ready, progressDeadline bool) {
	state := result.componentObject("status")
	generation, valid := componentInteger(result.componentObject("metadata")["generation"])
	observed, ok := componentInteger(state["observedGeneration"])
	if !valid || !ok || generation < 1 || observed != generation {
		return false, false
	}
	if kind == "Deployment" {
		for _, condition := range state.componentObjects("conditions") {
			if condition.string("type") == "Progressing" && condition.string("status") == "False" &&
				condition.string("reason") == "ProgressDeadlineExceeded" {
				return false, true
			}
		}
	}
	for _, key := range []string{"replicas", "updatedReplicas", "readyReplicas", "availableReplicas"} {
		if actual, ok := componentInteger(state[key]); !ok || actual != int64(desired) {
			return false, false
		}
	}
	for _, key := range []string{"unavailableReplicas", "terminatingReplicas"} {
		if actual := state[key]; actual != nil {
			if n, ok := componentInteger(actual); !ok || n != 0 {
				return false, false
			}
		}
	}
	if kind == "StatefulSet" {
		revision := state.string("updateRevision")
		n, ok := componentInteger(state["currentReplicas"])
		return revision != "" && revision == state.string("currentRevision") && ok && n == int64(desired), false
	}
	return true, false
}

func componentServiceReady(item document) bool {
	spec := item.componentObject("spec")
	ip := spec.string("clusterIP")
	if ip != "None" {
		if address, err := netip.ParseAddr(ip); err != nil || address.IsUnspecified() {
			return false
		}
	}
	if spec.string("type") != "LoadBalancer" {
		return true
	}
	for _, ingress := range item.componentObject("status").componentObject("loadBalancer").componentObjects("ingress") {
		if ip, err := netip.ParseAddr(ingress.string("ip")); err == nil && !ip.IsUnspecified() || ingress.string("hostname") != "" {
			return true
		}
	}
	return false
}
