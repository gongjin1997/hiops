package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"hiops/internal/delivery/version"
)

// DeploymentTarget 是服务选择与版本默认值合并后的实际部署输入。
type DeploymentTarget struct {
	Kind           string
	Problem        string `json:"problem,omitempty"`
	Hosts          []string
	Databases      []string `json:"databases,omitempty"`
	Port, Replicas int
	HostPorts      map[string]int    `json:"hostPorts,omitempty"`
	Spec           map[string]string `json:"spec,omitempty"`
}

// 部署规划按服务填端口，回滚按实际主机保留各自的端口。
func (t DeploymentTarget) portFor(host string) int {
	if t.HostPorts != nil {
		return t.HostPorts[host]
	}
	return t.Port
}

func (b ServiceBinding) Resolve(svc version.ServiceSpec) DeploymentTarget {
	t := DeploymentTarget{Kind: svc.TargetKind(b.TargetKind), Replicas: b.Replicas, Spec: b.Spec}
	if t.Kind == "host" {
		t.Hosts, t.Port = b.TargetHosts(), b.Port
		switch {
		case b.DynamicGroupID != "" && b.GroupMissing:
			t.Problem = fmt.Sprintf("服务 %s 的动态分组已删除，请重新选择", svc.Name)
		case b.DynamicGroupID != "" && len(b.GroupHosts) == 0:
			t.Problem = fmt.Sprintf("服务 %s 的动态分组没有匹配到在用主机", svc.Name)
		case len(t.Hosts) == 0:
			t.Problem = fmt.Sprintf("服务 %s 尚未选择目标主机", svc.Name)
		}
	}
	if t.Replicas <= 0 {
		t.Replicas = max(1, svc.DefaultReplicas)
	}
	if len(t.Spec) == 0 {
		t.Spec = svc.DefaultSpec
	}
	return t
}

// Resolver 只为当前产品建一次索引。数据库选择按用途复用，其他部署按服务选择。
func (b PlanBindings) Resolver() func(version.ServiceSpec) DeploymentTarget {
	byName := make(map[string]ServiceBinding, len(b.Services))
	for _, s := range b.Services {
		byName[s.ServiceName] = s
	}
	return func(svc version.ServiceSpec) DeploymentTarget {
		t := byName[svc.Name].Resolve(svc)
		if t.Kind == "database" {
			t = DeploymentTarget{Kind: "database", Replicas: 1, Databases: []string{b.database(svc.Connection).Connection}}
			if svc.Connection == "" {
				t.Problem = "请在交付清单中声明数据库连接"
			}
		}
		return t
	}
}

func resolvedTargets(services []version.ServiceSpec, bindings PlanBindings, scope serviceScope) map[string]DeploymentTarget {
	resolve := bindings.Resolver()
	targets := map[string]DeploymentTarget{}
	for i := range services {
		svc := &services[i]
		if !scope.includes(svc.Name) {
			continue
		}
		target := resolve(*svc)
		if target.Kind == "host" || target.Kind == "container" || target.Kind == "database" {
			targets[svc.Name] = target
		}
	}
	return targets
}

// PlanningRevision 只比较会影响本次部署的内容。主机顺序决定滚动发布的批次。
func PlanningRevision(services []version.ServiceSpec, bindings PlanBindings, selected []string) string {
	data, _ := json.Marshal(resolvedTargets(services, bindings, servicesIn(selected)))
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
