package legacyappmodel

import (
	"encoding/json"
	"reflect"
)

func (k *eksCAPI) matchCluster(out document, manifest eksCAPICluster, priorUID string) (string, bool) {
	meta := out.componentObject("metadata")
	annotations := meta.componentObject("annotations")
	uid := meta.string("uid")
	if out.string("apiVersion") != manifest.APIVersion || out.string("kind") != manifest.Kind ||
		meta.string("name") != manifest.Metadata.Name || meta.string("namespace") != k.namespace ||
		!componentUID.MatchString(uid) || priorUID != "" && priorUID != uid || eksCAPIGeneration(meta["generation"]) == 0 ||
		meta["deletionTimestamp"] != nil || meta["deletionGracePeriodSeconds"] != nil || meta.string("generateName") != "" ||
		len(meta.componentObjects("ownerReferences")) != 0 || annotations["cluster.x-k8s.io/paused"] != nil {
		return "", false
	}
	for _, key := range []string{eksCAPIAttemptKey, eksCAPISpecKey, eksCAPIDescKey, eksCAPICreatorKey} {
		want, expected := manifest.Metadata.Annotations[key]
		got, present := annotations[key]
		if expected != present || expected && got != want {
			return "", false
		}
	}

	actual := out.componentObject("spec")
	if actual == nil {
		return "", false
	}
	// These references and the endpoint are populated by the approved CAPI
	// controllers. The network and topology remain the exact submitted intent.
	for key, value := range actual {
		switch key {
		case "clusterNetwork", "topology":
		case "controlPlaneRef", "infrastructureRef", "controlPlaneEndpoint":
			if _, ok := value.(map[string]any); !ok {
				return "", false
			}
		case "paused":
			if value != false {
				return "", false
			}
		default:
			return "", false
		}
	}
	wantedBytes, err := json.Marshal(manifest.Spec)
	if err != nil {
		return "", false
	}
	want, err := decodeESImportObject(wantedBytes)
	if err != nil || !reflect.DeepEqual(actual["clusterNetwork"], want["clusterNetwork"]) {
		return "", false
	}
	actualTopology, wantedTopology := actual.componentObject("topology"), want.componentObject("topology")
	if !eksCAPINormalizeTopology(actualTopology) || !eksCAPINormalizeTopology(wantedTopology) || !reflect.DeepEqual(actualTopology, wantedTopology) {
		return "", false
	}
	return uid, true
}

func eksCAPINormalizeTopology(topology document) bool {
	if topology == nil {
		return false
	}
	if value, exists := topology["variables"]; exists {
		byName, ok := eksCAPIObjectListByKey(value, "name")
		if !ok {
			return false
		}
		topology["variables"] = byName
	}
	if workers, exists := topology["workers"]; exists {
		obj, ok := workers.(map[string]any)
		if !ok {
			return false
		}
		byName, ok := eksCAPIObjectListByKey(obj["machineDeployments"], "name")
		if !ok {
			return false
		}
		obj["machineDeployments"] = byName
	}
	return true
}

func eksCAPIObjectListByKey(value any, key string) (map[string]document, bool) {
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	rows := make(map[string]document, len(items))
	for _, item := range items {
		raw, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		row := document(raw)
		name := row.string(key)
		if name == "" || rows[name] != nil {
			return nil, false
		}
		rows[name] = row
	}
	return rows, true
}

func eksCAPIGeneration(value any) int64 {
	number, ok := value.(json.Number)
	if !ok {
		return 0
	}
	generation, err := number.Int64()
	if err != nil || generation < 1 {
		return 0
	}
	return generation
}

func eksCAPIClusterOutcome(out document) CSBStackOutcome {
	generation := eksCAPIGeneration(out.componentObject("metadata")["generation"])
	status := out.componentObject("status")
	if generation == 0 || eksCAPIGeneration(status["observedGeneration"]) != generation {
		return CSBStackWaiting
	}
	// Failed is the terminal phase in the v1beta2 contract. Individual False
	// conditions normally describe repairable controller or provider work.
	if status.string("phase") == "Failed" || status.string("phase") == "Deleting" {
		return CSBStackFailed
	}
	conditions, ok := eksCAPIObjectListByKey(status["conditions"], "type")
	if !ok {
		return CSBStackWaiting
	}
	for _, condition := range []string{"Deleting", "Paused"} {
		if blocked := conditions[condition]; blocked.string("status") == "True" {
			return CSBStackWaiting
		}
	}
	for _, condition := range []string{"Available", "InfrastructureReady", "ControlPlaneAvailable", "WorkersAvailable", "TopologyReconciled", "RemoteConnectionProbe"} {
		current := conditions[condition]
		if current.string("status") != "True" || eksCAPIGeneration(current["observedGeneration"]) != generation {
			return CSBStackWaiting
		}
	}
	return CSBStackSucceeded
}
