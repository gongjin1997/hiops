package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type eksCAPICluster struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   eksCAPIMeta       `json:"metadata"`
	Spec       eksCAPIWantedSpec `json:"spec"`
}

type eksCAPIMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Annotations map[string]string `json:"annotations"`
}

type eksCAPIWantedSpec struct {
	ClusterNetwork *eksCAPIClusterNetwork `json:"clusterNetwork,omitempty"`
	Topology       eksCAPITopology        `json:"topology"`
}

type eksCAPIClusterNetwork struct {
	Pods          *eksCAPINetworkRanges `json:"pods,omitempty"`
	Services      *eksCAPINetworkRanges `json:"services,omitempty"`
	ServiceDomain string                `json:"serviceDomain,omitempty"`
}

type eksCAPINetworkRanges struct {
	CIDRBlocks []string `json:"cidrBlocks"`
}

type eksCAPITopology struct {
	ClassRef     eksCAPIClassRef     `json:"classRef"`
	Version      string              `json:"version"`
	ControlPlane eksCAPIControlPlane `json:"controlPlane"`
	Workers      *eksCAPIWorkers     `json:"workers,omitempty"`
	Variables    []eksCAPIValue      `json:"variables,omitempty"`
}

type eksCAPIClassRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type eksCAPIControlPlane struct {
	Replicas int32 `json:"replicas"`
}

type eksCAPIWorkers struct {
	MachineDeployments []eksCAPIMachineDeployment `json:"machineDeployments"`
}

type eksCAPIMachineDeployment struct {
	Name     string `json:"name"`
	Class    string `json:"class"`
	Replicas int32  `json:"replicas"`
}

type eksCAPIValue struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func (k *eksCAPI) manifest(plan EKSPlan, attempt string) eksCAPICluster {
	cfg := k.cfg
	annotations := map[string]string{eksCAPIAttemptKey: attempt, eksCAPICreatorKey: plan["createdBy"]}
	if desc := plan["clusterDesc"]; desc != "" {
		annotations[eksCAPIDescKey] = desc
	}
	manifest := eksCAPICluster{
		APIVersion: eksCAPIAPIVersion, Kind: "Cluster",
		Metadata: eksCAPIMeta{Name: plan["clusterName"], Namespace: k.namespace, Annotations: annotations},
		Spec: eksCAPIWantedSpec{Topology: eksCAPITopology{
			ClassRef: eksCAPIClassRef{Name: cfg.ClusterClass, Namespace: k.namespace}, Version: cfg.Version,
			ControlPlane: eksCAPIControlPlane{Replicas: cfg.ControlPlaneReplicas},
		}},
	}
	topology := &manifest.Spec.Topology
	if cfg.ServiceDomain != "" || len(cfg.PodCIDRs) != 0 || len(cfg.ServiceCIDRs) != 0 {
		network := &eksCAPIClusterNetwork{ServiceDomain: cfg.ServiceDomain}
		if len(cfg.PodCIDRs) != 0 {
			network.Pods = &eksCAPINetworkRanges{CIDRBlocks: cfg.PodCIDRs}
		}
		if len(cfg.ServiceCIDRs) != 0 {
			network.Services = &eksCAPINetworkRanges{CIDRBlocks: cfg.ServiceCIDRs}
		}
		manifest.Spec.ClusterNetwork = network
	}
	if len(cfg.Workers) != 0 {
		workers := &eksCAPIWorkers{MachineDeployments: make([]eksCAPIMachineDeployment, 0, len(cfg.Workers))}
		for _, worker := range cfg.Workers {
			replicas := worker.Replicas
			if worker.ReplicasFromPlan {
				n, _ := strconv.ParseInt(plan["buyNum"], 10, 32)
				replicas = int32(n)
			}
			workers.MachineDeployments = append(workers.MachineDeployments, eksCAPIMachineDeployment{
				Name: worker.Name, Class: worker.Class, Replicas: replicas,
			})
		}
		topology.Workers = workers
	}
	for key, values := range k.variables {
		topology.Variables = append(topology.Variables, eksCAPIValue{Name: cfg.VariableMappings[key].Name, Value: values[plan[key]]})
	}
	for name, value := range k.static {
		topology.Variables = append(topology.Variables, eksCAPIValue{Name: name, Value: value})
	}
	slices.SortFunc(topology.Variables, func(a, b eksCAPIValue) int { return strings.Compare(a.Name, b.Name) })
	identity, _ := json.Marshal(struct {
		Plan         EKSPlan        `json:"plan"`
		Cluster      eksCAPICluster `json:"cluster"`
		Registration string         `json:"registration"`
	}{plan, manifest, k.registrationHash})
	annotations[eksCAPISpecKey] = eksCAPIDigest(identity)
	return manifest
}

func (k *eksCAPI) clusterRequest(ctx context.Context, method, name string, body []byte, expected int) (document, int) {
	endpoint := k.endpoint + "apis/" + eksCAPIAPIVersion + "/namespaces/" + k.namespace + "/clusters"
	if name != "" {
		endpoint += "/" + name
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0
	}
	// A write that loses its response is recovered only via GET.
	req.GetBody = nil
	req.Header.Set("Authorization", k.authorization)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := k.client.Do(req)
	if err != nil {
		return nil, 0
	}
	defer response.Body.Close()
	if response.StatusCode != expected {
		return nil, response.StatusCode
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxCSBStackBody+1))
	if err != nil || len(raw) > maxCSBStackBody || !utf8.Valid(raw) {
		return nil, 0
	}
	out, err := decodeESImportObject(raw)
	if err != nil {
		return nil, 0
	}
	return out, response.StatusCode
}

func (k *eksCAPI) submit(ctx context.Context, plan EKSPlan, attempt string, before func(context.Context) (bool, error)) (CSBStackReceipt, error) {
	notSent := CSBStackReceipt{Outcome: CSBStackNotSent}
	if err := k.validate(plan); err != nil {
		return notSent, err
	}
	if !validXACAttempt(attempt) || before == nil {
		return notSent, errEKSCAPIPlan
	}
	if err := ctx.Err(); err != nil {
		return notSent, err
	}
	manifest := k.manifest(plan, attempt)
	body, err := json.Marshal(manifest)
	if err != nil || len(body) > maxCSBStackBody {
		return notSent, errEKSCAPIPlan
	}
	if permitted, err := before(ctx); err != nil || !permitted {
		return notSent, err
	}
	out, status := k.clusterRequest(ctx, http.MethodPost, "", body, http.StatusCreated)
	switch {
	case status == http.StatusCreated:
		if uid, ok := k.matchCluster(out, manifest, ""); ok {
			return CSBStackReceipt{Outcome: CSBStackAccepted, ID: uid}, nil
		}
	case status == http.StatusConflict:
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true, Status: "cluster-conflict"}, nil
	case componentKubeDenied(status):
		return CSBStackReceipt{Outcome: CSBStackRejected, Terminal: true, Status: "cluster-create-rejected"}, nil
	}
	return CSBStackReceipt{Outcome: CSBStackUnknown}, nil
}

func (k *eksCAPI) recover(ctx context.Context, plan EKSPlan, attempt string) (id string, ok bool, err error) {
	if err := k.validate(plan); err != nil || !validXACAttempt(attempt) {
		return "", false, errEKSCAPIPlan
	}
	manifest := k.manifest(plan, attempt)
	out, status := k.clusterRequest(ctx, http.MethodGet, manifest.Metadata.Name, nil, http.StatusOK)
	switch status {
	case http.StatusOK:
		id, ok = k.matchCluster(out, manifest, "")
		return id, ok, nil
	case http.StatusNotFound:
		return "", false, nil
	default:
		return "", false, errEKSCAPIRead
	}
}

func (k *eksCAPI) observe(ctx context.Context, plan EKSPlan, attempt, id string) (CSBStackReceipt, error) {
	if err := k.validate(plan); err != nil || !validXACAttempt(attempt) || !componentUID.MatchString(id) {
		return CSBStackReceipt{Outcome: CSBStackNotSent}, errEKSCAPIPlan
	}
	manifest := k.manifest(plan, attempt)
	out, status := k.clusterRequest(ctx, http.MethodGet, manifest.Metadata.Name, nil, http.StatusOK)
	switch status {
	case http.StatusOK:
		if _, ok := k.matchCluster(out, manifest, id); !ok {
			return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Terminal: true, Status: "cluster-identity-changed"}, nil
		}
	case http.StatusNotFound:
		return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Terminal: true, Status: "cluster-missing"}, nil
	default:
		return CSBStackReceipt{Outcome: CSBStackUnknown, ID: id, Status: "cluster-observation-unavailable"}, nil
	}
	switch eksCAPIClusterOutcome(out) {
	case CSBStackSucceeded:
		return CSBStackReceipt{Outcome: CSBStackSucceeded, ID: id, Terminal: true, Status: "2"}, nil
	case CSBStackFailed:
		return CSBStackReceipt{Outcome: CSBStackFailed, ID: id, Terminal: true, Status: "4"}, nil
	default:
		return CSBStackReceipt{Outcome: CSBStackWaiting, ID: id, Status: "running"}, nil
	}
}
