package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"path/filepath"

	"liveops/internal/legacycmdb"
)

// Additional environments get the package transport only when their exact
// environment/application has a registered command with an approved package.
func (p *Provider) WithIACPackageScope(source *Provider, environment, app string) *Provider {
	if source == nil || source.cloudRuntime == nil {
		return p
	}
	for k, r := range source.cloudRuntime.saltCommands {
		if k.project == environment && k.app == app && r.Package != nil {
			local := Provider{}
			if p != nil {
				local = *p
			}
			local.packageRuntime = source.cloudRuntime
			local.packageEnv, local.packageApp = environment, app
			return &local
		}
	}
	return p
}

func (p *Provider) iacPackageCloud(environment, app string) *CloudRuntime {
	if p == nil || environment == "" || app == "" {
		return nil
	}
	if p.packageRuntime != nil {
		if environment != p.packageEnv || app != p.packageApp {
			return nil
		}
		return p.packageRuntime
	}
	return p.cloudRuntime
}

func (c *CloudRuntime) iacPackageGateway() string {
	return resourceNetworkID("iac-package-gateway", c.endpoint, c.catalog.SaltMasterAppID, c.catalog.SaltAPIKey, c.catalog.SaltLoginKey,
		filepath.Clean(c.catalog.SaltFileRoot), filepath.Clean(c.catalog.SaltScriptRoot))
}

func (s service) resolvePackageHosts(ctx context.Context, env, actor string, names []string, requested, cleanup document) ([]legacycmdb.DeploymentHost, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	targets := make(map[string]string, len(names))
	for _, name := range names {
		addr, err := netip.ParseAddr(requested.string(name))
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() {
			return nil, modelError("部署节点地址无效")
		}
		targets[name] = addr.Unmap().String()
	}
	bindings, err := s.bindPackageNodes(ctx, tx, env, actor, targets)
	if err != nil {
		return nil, err
	}
	hosts := make([]legacycmdb.DeploymentHost, 0, len(names))
	for _, name := range names {
		if bindings[name] == "" {
			return nil, modelError("主机名称、地址或执行权限与本环境登记不符")
		}
		_, remove := cleanup[name]
		hosts = append(hosts, legacycmdb.DeploymentHost{Name: name, Address: targets[name], Cleanup: remove, NodeBinding: bindings[name]})
	}
	return hosts, tx.Commit()
}

func (s service) confirmPackageNodes(ctx context.Context, tx *sql.Tx, env, actor string, hosts []legacycmdb.DeploymentHost) error {
	if s.bindPackageNodes == nil {
		return modelError("当前环境缺少节点授权")
	}
	targets := make(map[string]string, len(hosts))
	for _, h := range hosts {
		targets[h.Name] = h.Address
	}
	current, err := s.bindPackageNodes(ctx, tx, env, actor, targets)
	if err != nil {
		return err
	}
	for _, h := range hosts {
		if h.NodeBinding == "" || current[h.Name] != h.NodeBinding {
			return modelError("本次作业的节点身份、地址或执行权限已变更")
		}
	}
	return nil
}

func (s service) permittedPackageHost(ctx context.Context, tx *sql.Tx, job document, host string) (bool, error) {
	h, ok, err := legacycmdb.DeploymentHostBinding(ctx, tx, job.string("project"), job.string("appid"), job.string("id"), job.string("createdBy"), host)
	if err != nil || !ok {
		return false, err
	}
	err = s.confirmPackageNodes(ctx, tx, job.string("project"), job.string("createdBy"), []legacycmdb.DeploymentHost{h})
	var denied modelError
	if errors.As(err, &denied) {
		return false, nil
	}
	return err == nil, err
}

// WithIACScriptScope attaches only the registered script transport to a second
// environment. Other cloud operations continue using their own settings.
func (p *Provider) WithIACScriptScope(source *Provider, env, app string) *Provider {
	if source == nil || source.cloudRuntime == nil {
		return p
	}
	for k := range source.cloudRuntime.saltCommands {
		if k.project != env || k.app != app {
			continue
		}
		var out Provider
		if p != nil {
			out = *p
		}
		out.scriptRuntime, out.scriptEnv, out.scriptApp = source.cloudRuntime, env, app
		return &out
	}
	return p
}

func (p *Provider) iacScriptCloud(env, app string) *CloudRuntime {
	if p == nil || app == "" {
		return nil
	}
	if p.scriptRuntime != nil {
		if p.scriptEnv != env || p.scriptApp != app {
			return nil
		}
		return p.scriptRuntime
	}
	return p.cloudRuntime
}
