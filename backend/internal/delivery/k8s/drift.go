package k8s

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"reflect"
	"sort"
	"strings"
	"time"

	"hiops/internal/environment"
	"hiops/internal/store"
)

// K8sDriftFinding reports one missing or modified managed Kubernetes object.
type K8sDriftFinding struct {
	ServiceName string `json:"serviceName" label:"服务名称"`
	Kind        string `json:"kind" label:"资源类型"`
	Namespace   string `json:"namespace" label:"命名空间"`
	Name        string `json:"name" label:"对象名称"`
	DriftType   string `json:"driftType" label:"漂移类型"` // object_missing, field_drifted, inspect_error
	FieldPath   string `json:"fieldPath,omitempty" label:"差异字段"`
	Message     string `json:"message" label:"说明"`
}

// K8sDriftReport summarizes live Kubernetes cluster comparison against last applied manifests (P5-20 #4).
type K8sDriftReport struct {
	EnvID           string            `json:"envId" label:"环境编号"`
	CheckedServices int               `json:"checkedServices" label:"检查服务数"`
	CheckedObjects  int               `json:"checkedObjects" label:"检查对象数"`
	DriftedCount    int               `json:"driftedCount" label:"漂移项数"`
	Drifted         bool              `json:"drifted" label:"是否存在漂移"`
	Findings        []K8sDriftFinding `json:"findings" label:"漂移明细"`
	CheckedAt       time.Time         `json:"checkedAt" label:"检查时间"`
}

// RunK8sDriftCheck compares every managed Kubernetes object from delivery_k8s_applied_snapshots
// against the live cluster state via K8s API and flags drifted services in delivery_live_inventory.
func RunK8sDriftCheck(ctx context.Context, db *sql.DB, credKey, envID, serviceFilter, actorID string) (K8sDriftReport, error) {
	cluster, ok, err := environment.ResolveK8sCluster(ctx, db, credKey, envID)
	if err != nil {
		return K8sDriftReport{}, err
	}
	if !ok {
		return K8sDriftReport{}, httpx.Rejection("当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}
	client, err := environment.BuildK8sHTTPClient(cluster, 20*time.Second)
	if err != nil {
		return K8sDriftReport{}, err
	}

	q := `SELECT environment_id, service_name, revision_id, render_digest, namespace, rendered_docs, applied_run_id, updated_at
FROM delivery_k8s_applied_snapshots WHERE environment_id=$1`
	args := []any{envID}
	if strings.TrimSpace(serviceFilter) != "" {
		q += ` AND service_name=$2`
		args = append(args, strings.TrimSpace(serviceFilter))
	}
	q += ` ORDER BY service_name ASC`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return K8sDriftReport{}, err
	}
	defer rows.Close()

	var snaps []AppliedSnapshot
	for rows.Next() {
		var snap AppliedSnapshot
		var rawDocs []byte
		if err := rows.Scan(&snap.EnvID, &snap.ServiceName, &snap.RevisionID, &snap.RenderDigest, &snap.Namespace, &rawDocs, &snap.AppliedRunID, &snap.UpdatedAt); err != nil {
			return K8sDriftReport{}, err
		}
		_ = json.Unmarshal(rawDocs, &snap.RenderedDocs)
		snaps = append(snaps, snap)
	}
	if err := rows.Err(); err != nil {
		return K8sDriftReport{}, err
	}

	report := K8sDriftReport{
		EnvID:           envID,
		CheckedServices: len(snaps),
		Findings:        []K8sDriftFinding{},
		CheckedAt:       time.Now().UTC(),
	}
	driftedServices := map[string][]string{}

	for _, snap := range snaps {
		for _, expected := range snap.RenderedDocs {
			report.CheckedObjects++
			kind, ns, name := docIdentity(expected, snap.Namespace)
			live, exists, gerr := getResource(ctx, client, cluster, kind, ns, name)
			if gerr != nil {
				msg := fmt.Sprintf("查询集群对象 %s/%s/%s 失败：%v", kind, ns, name, gerr)
				report.Findings = append(report.Findings, K8sDriftFinding{
					ServiceName: snap.ServiceName, Kind: kind, Namespace: ns, Name: name,
					DriftType: "inspect_error", Message: msg,
				})
				driftedServices[snap.ServiceName] = append(driftedServices[snap.ServiceName], msg)
				continue
			}
			if !exists {
				msg := fmt.Sprintf("集群中缺少受管对象 %s/%s/%s", kind, ns, name)
				report.Findings = append(report.Findings, K8sDriftFinding{
					ServiceName: snap.ServiceName, Kind: kind, Namespace: ns, Name: name,
					DriftType: "object_missing", Message: msg,
				})
				driftedServices[snap.ServiceName] = append(driftedServices[snap.ServiceName], msg)
				continue
			}
			if diffPath, diffMsg := diffManagedObject(expected, live); diffPath != "" {
				msg := fmt.Sprintf("集群对象 %s/%s/%s 受管字段 %s 发生漂移：%s", kind, ns, name, diffPath, diffMsg)
				report.Findings = append(report.Findings, K8sDriftFinding{
					ServiceName: snap.ServiceName, Kind: kind, Namespace: ns, Name: name,
					DriftType: "field_drifted", FieldPath: diffPath, Message: msg,
				})
				driftedServices[snap.ServiceName] = append(driftedServices[snap.ServiceName], msg)
			}
		}
	}

	report.DriftedCount = len(report.Findings)
	report.Drifted = report.DriftedCount > 0

	// Flag drifted container services in delivery_live_inventory_events as unacknowledged drift (待核对).
	for svc, msgs := range driftedServices {
		targetKey := "container:" + svc
		summary := strings.Join(msgs, "；")
		if _, err := db.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(
 id, environment_id, target_key, source_kind, run_id, summary, actor
) VALUES($1,$2,$3,'k8s_drift',$4,$5,$6)`,
			store.UID(), envID, targetKey, "k8s-drift-check", summary, actorID); err != nil {
			return K8sDriftReport{}, err
		}
	}

	return report, nil
}

// diffManagedObject checks that every field owned by the rendered manifest matches the live
// Kubernetes object (ignoring cluster-added status, resourceVersion, third-party annotations, etc.).
func diffManagedObject(expected, live map[string]any) (string, string) {
	if em, ok := expected["metadata"].(map[string]any); ok {
		lm, _ := live["metadata"].(map[string]any)
		if el, ok := em["labels"].(map[string]any); ok {
			ll, _ := lm["labels"].(map[string]any)
			if p, msg := subsetDiff("metadata.labels", el, ll); p != "" {
				return p, msg
			}
		}
	}
	if kind, _, _ := docIdentity(expected, ""); kind == "Secret" {
		return diffSecretData(expected, live)
	}
	for _, section := range []string{"spec", "data", "stringData", "rules"} {
		ev, has := expected[section]
		if !has {
			continue
		}
		lv := live[section]
		if p, msg := subsetDiff(section, ev, lv); p != "" {
			return p, msg
		}
	}
	return "", ""
}

// diffSecretData compares Secret data/stringData without ever echoing secret values
// into drift findings or inventory event summaries, and accepts Kubernetes's
// write-only stringData -> base64 data conversion on live objects.
func diffSecretData(expected, live map[string]any) (string, string) {
	liveData, _ := live["data"].(map[string]any)
	liveStringData, _ := live["stringData"].(map[string]any)

	if expData, ok := expected["data"].(map[string]any); ok {
		keys := make([]string, 0, len(expData))
		for k := range expData {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			actual, exists := liveData[k]
			if !exists {
				return "data." + k, "Secret 受管键在集群中缺失（内容已脱敏）"
			}
			if fmt.Sprint(expData[k]) != fmt.Sprint(actual) {
				return "data." + k, "Secret 受管字段与上次应用结果不一致（内容已脱敏）"
			}
		}
	}

	if expStr, ok := expected["stringData"].(map[string]any); ok {
		keys := make([]string, 0, len(expStr))
		for k := range expStr {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			want := fmt.Sprint(expStr[k])
			if actual, exists := liveStringData[k]; exists {
				if fmt.Sprint(actual) != want {
					return "stringData." + k, "Secret 受管字段与上次应用结果不一致（内容已脱敏）"
				}
				continue
			}
			if b64, exists := liveData[k]; exists {
				decoded, err := base64.StdEncoding.DecodeString(fmt.Sprint(b64))
				if err != nil || string(decoded) != want {
					return "stringData." + k, "Secret 受管字段与上次应用结果不一致（内容已脱敏）"
				}
				continue
			}
			return "stringData." + k, "Secret 受管键在集群中缺失（内容已脱敏）"
		}
	}
	return "", ""
}

func subsetDiff(path string, expected, actual any) (string, string) {
	switch ev := expected.(type) {
	case map[string]any:
		av, ok := actual.(map[string]any)
		if !ok {
			return path, fmt.Sprintf("期望对象，实际为 %v", actual)
		}
		keys := make([]string, 0, len(ev))
		for k := range ev {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			subE := ev[k]
			subA, exists := av[k]
			if !exists {
				return path + "." + k, fmt.Sprintf("期望 %v，集群中缺失", subE)
			}
			if p, m := subsetDiff(path+"."+k, subE, subA); p != "" {
				return p, m
			}
		}
		return "", ""
	case []any:
		av, ok := actual.([]any)
		if !ok || len(av) != len(ev) {
			return path, fmt.Sprintf("数组长度不一致（期望 %d，实际 %d）", len(ev), len(av))
		}
		for i := range ev {
			if p, m := subsetDiff(fmt.Sprintf("%s[%d]", path, i), ev[i], av[i]); p != "" {
				return p, m
			}
		}
		return "", ""
	default:
		if fmt.Sprint(ev) == fmt.Sprint(actual) || reflect.DeepEqual(ev, actual) {
			return "", ""
		}
		return path, fmt.Sprintf("期望 %v，实际 %v", ev, actual)
	}
}
