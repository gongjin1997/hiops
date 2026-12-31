package k8s

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/deploy/step"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// K8sDriftFinding reports one missing or modified managed Kubernetes object.
type K8sDriftFinding struct {
	Product     string `json:"product" label:"产品" required:"true"`
	ServiceName string `json:"serviceName" label:"服务名称"`
	Kind        string `json:"kind" label:"资源类型"`
	Namespace   string `json:"namespace" label:"命名空间"`
	Name        string `json:"name" label:"对象名称"`
	DriftType   string `json:"driftType" label:"漂移类型"` // object_missing, field_drifted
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

var errSnapshotChanged = errors.New("检查期间服务的应用快照已变化，请重新检查")

// 集群读取不占用数据库事务。只有全部对象成功比对，才写待核对记录与审计。
func runDriftCheck(ctx context.Context, db *sql.DB, credKey, envID, product, service string, actor httpx.Actor) (K8sDriftReport, error) {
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

	snaps, err := appliedSnapshots(ctx, db, envID, product, service)
	if err != nil {
		return K8sDriftReport{}, httpx.Rejection("无法读取已应用的容器快照，请核对部署记录后重试")
	}
	if len(snaps) == 0 {
		return K8sDriftReport{}, httpx.Rejection("没有可供比对的容器应用快照，请确认服务已部署")
	}
	report := K8sDriftReport{EnvID: envID, CheckedServices: len(snaps), Findings: []K8sDriftFinding{}, CheckedAt: time.Now().UTC()}
	var ids, targets, services, summaries pq.StringArray
	for _, snap := range snaps {
		var messages []string
		for _, expected := range snap.RenderedDocs {
			kind, ns, name := docIdentity(expected, snap.Namespace)
			live, exists, err := getResource(ctx, client, cluster, kind, ns, name)
			gotKind, gotNS, gotName := docIdentity(live, ns)
			if err != nil || exists && (gotKind != kind || gotNS != ns || gotName != name) {
				return K8sDriftReport{}, httpx.Rejection("读取集群对象失败，漂移检查未完成，请检查集群连接和读取权限")
			}
			report.CheckedObjects++
			f := K8sDriftFinding{Product: snap.Product, ServiceName: snap.ServiceName, Kind: kind, Namespace: ns, Name: name}
			if !exists {
				f.DriftType = "object_missing"
				f.Message = fmt.Sprintf("集群中缺少受管对象 %s/%s/%s", kind, ns, name)
			} else if path, diff := diffManagedObject(expected, live); path != "" {
				f.DriftType, f.FieldPath = "field_drifted", path
				f.Message = fmt.Sprintf("集群对象 %s/%s/%s 受管字段 %s 发生漂移：%s", kind, ns, name, path, diff)
			} else {
				continue
			}
			report.Findings = append(report.Findings, f)
			messages = append(messages, f.Message)
		}
		if len(messages) > 0 {
			ids = append(ids, store.UID())
			services = append(services, snap.ServiceName)
			targets = append(targets, step.ContainerTargetKey(snap.Product, snap.ServiceName))
			summaries = append(summaries, strings.Join(messages, "；"))
		}
	}
	report.DriftedCount = len(report.Findings)
	report.Drifted = report.DriftedCount > 0

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return K8sDriftReport{}, err
	}
	defer tx.Rollback()
	if err := confirmSnapshots(ctx, tx, envID, product, service, snaps); err != nil {
		return K8sDriftReport{}, err
	}
	if len(ids) > 0 {
		result, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,service_name,source_kind,run_id,summary,actor)
 SELECT id,$1,target,service,'k8s_drift','k8s-drift-check',summary,$2 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[]) AS event(id,target,service,summary)`, envID, actor.ID, ids, targets, services, summaries)
		if err := store.RequireRows(result, err, len(ids)); err != nil {
			return K8sDriftReport{}, err
		}
	}
	ev := manifestAudit(envID, actor, "k8s.drift_check", envID, map[string]any{"product": product, "serviceName": service, "checkedObjects": report.CheckedObjects, "driftedCount": report.DriftedCount})
	if err := audit.RecordEnv(ctx, tx, ev); err != nil {
		return K8sDriftReport{}, err
	}
	if err := tx.Commit(); err != nil {
		return K8sDriftReport{}, err
	}
	return report, nil
}

// 复核快照时只锁定版本信息。服务新增、删除、重新应用都需要重新比对。
func confirmSnapshots(ctx context.Context, tx *sql.Tx, envID, product, service string, snaps []AppliedSnapshot) error {
	n := 0
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var now AppliedSnapshot
		if err := rows.Scan(&now.Product, &now.ServiceName, &now.RevisionID, &now.RenderDigest, &now.AppliedRunID, &now.UpdatedAt); err != nil {
			return err
		}
		if n >= len(snaps) {
			return errSnapshotChanged
		}
		was := snaps[n]
		if now.Product != was.Product || now.ServiceName != was.ServiceName || now.RevisionID != was.RevisionID || now.RenderDigest != was.RenderDigest || now.AppliedRunID != was.AppliedRunID || !now.UpdatedAt.Equal(was.UpdatedAt) {
			return errSnapshotChanged
		}
		n++
		return nil
	}, `SELECT product,service_name,revision_id,render_digest,applied_run_id,updated_at FROM delivery_k8s_applied_snapshots
 WHERE environment_id=$1 AND ($2='' OR product=$2) AND ($3='' OR service_name=$3) ORDER BY product,service_name FOR SHARE`, envID, product, service)
	if err == nil && n != len(snaps) {
		return errSnapshotChanged
	}
	return err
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
