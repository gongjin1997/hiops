package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"

	"hiops/internal/delivery/version"
)

// DeploymentTarget 是服务选择与版本默认值合并后的实际部署输入。
type DeploymentTarget struct {
	Kind           string
	Hosts          []string
	Port, Replicas int
	Spec           map[string]string `json:"spec,omitempty"`
}

func (b ServiceBinding) Resolve(svc version.ServiceSpec) DeploymentTarget {
	t := DeploymentTarget{Kind: svc.TargetKind(b.TargetKind), Replicas: b.Replicas, Spec: b.Spec}
	if t.Kind == "host" {
		t.Hosts, t.Port = b.TargetHosts(), b.Port
	}
	if t.Replicas <= 0 {
		t.Replicas = max(1, svc.DefaultReplicas)
	}
	if len(t.Spec) == 0 {
		t.Spec = svc.DefaultSpec
	}
	return t
}

// PlanningRevision 只比较会影响本次部署的内容。主机顺序决定滚动发布的批次。
func PlanningRevision(services []version.ServiceSpec, bindings []ServiceBinding, selected []string) string {
	byName := map[string]ServiceBinding{}
	for _, b := range bindings {
		byName[b.ServiceName] = b
	}
	scope := make(map[string]bool, len(selected))
	for _, name := range selected {
		scope[name] = true
	}
	targets := map[string]DeploymentTarget{}
	for i := range services {
		svc := &services[i]
		if len(scope) > 0 && !scope[svc.Name] {
			continue
		}
		target := byName[svc.Name].Resolve(*svc)
		if target.Kind == "host" || target.Kind == "container" {
			targets[svc.Name] = target
		}
	}
	data, _ := json.Marshal(targets)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// LockPlanning 串行化同环境、同产品的现场编辑与工程确认，包括尚未插入的首条绑定。
func LockPlanning(ctx context.Context, tx *sql.Tx, env, product string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(json_build_array('site-plan', $1::text, $2::text)::text,0))`, env, product)
	return err
}

// 规划可能经过外部容器检查。提交前在持锁事务中复核一次，避免用户确认的是旧目标。
func (s *Service) PlanningRevisionTx(ctx context.Context, tx *sql.Tx, env string, pv version.ProductVersion, selected []string) (string, error) {
	bindings, err := s.loadSiteBindingsTx(ctx, tx, env, pv.Product, nil)
	if err != nil {
		return "", err
	}
	return PlanningRevision(pv.Services, bindings, selected), nil
}
