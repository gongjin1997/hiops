package foundation

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"hiops/internal/store"
)

// 同一对模板修订和脚本登记用于目录、开工、复核和交付选用。
// 即使同名脚本修改后又换回相同正文，也须重新选择它的新登记。
const versions = `
 JOIN deploy_template_versions i ON i.environment_id=f.environment_id AND i.template_id=f.template_id AND i.revision=f.install_revision
 JOIN deploy_template_versions c ON c.environment_id=f.environment_id AND c.template_id=f.template_id AND c.revision=f.check_revision`

const available = `i.live AND c.live AND NOT EXISTS (
 SELECT 1 FROM (VALUES (i.steps->0->'config',f.install_binding),(c.steps->0->'config',f.check_binding)) b(cfg,rev)
 WHERE NOT EXISTS (SELECT 1 FROM ops_script_sources s WHERE s.environment_id=f.environment_id
     AND s.id=b.cfg->>'scriptId' AND s.registry_revision=b.rev AND s.script_status='approved'
     AND s.sha256=b.cfg->>'scriptDigest' AND s.sha256=s.file_digest)
    OR NOT EXISTS (SELECT 1 FROM ops_execution_accounts u WHERE u.environment_id=f.environment_id
     AND u.username=b.cfg->>'execUser' AND u.deleted_at IS NULL))`

func plans(ctx context.Context, q store.Queryer, env, id string) ([]FoundationPlan, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, p *FoundationPlan) error {
		var install, check []byte
		if err := row.Scan(&p.ID, &p.Preset, &p.Name, &p.Version, &p.Description, pq.Array(&p.Outputs), &p.LocalOnly,
			&p.InstallRevision, &p.CheckVersion, &p.CheckRevision, &p.InstallUser, &p.CheckUser, &p.installID, &p.checkID, &install, &check, &p.RequiresMedia, &p.Available); err != nil {
			return err
		}
		var err error
		if p.InstallInputs, err = publicParams(install); err == nil {
			p.CheckInputs, err = publicParams(check)
		}
		return err
	}, `SELECT f.template_id,f.preset,i.name,i.version,i.description,f.output_keys,f.local_only,
 i.revision,c.version,c.revision,i.steps->0->'config'->>'execUser',c.steps->0->'config'->>'execUser',
 i.steps->0->'config'->>'scriptId',c.steps->0->'config'->>'scriptId',i.parameters,c.parameters,f.requires_media,`+available+` FROM deploy_foundations f`+versions+`
 WHERE f.environment_id=$1 AND f.archived_at IS NULL AND ($2='' OR f.template_id=$2) ORDER BY i.seq DESC`, env, id)
}

func Plan(ctx context.Context, q store.Queryer, env, id string) (FoundationPlan, error) {
	if id == "" {
		return FoundationPlan{}, sql.ErrNoRows
	}
	rows, err := plans(ctx, q, env, id)
	if err != nil {
		return FoundationPlan{}, err
	}
	if len(rows) != 1 {
		return FoundationPlan{}, sql.ErrNoRows
	}
	if !rows[0].Available {
		return FoundationPlan{}, staleRecord()
	}
	return rows[0], nil
}

func Catalog(ctx context.Context, tx *sql.Tx, env string, includeUses, includeMedia bool) (c FoundationCatalog, err error) {
	c.Presets = Presets()
	c.Plans, err = plans(ctx, tx, env, "")
	if err == nil {
		c.Instances, err = Instances(ctx, tx, env, "")
	}
	if err == nil && includeMedia && len(c.Plans) > 0 {
		err = fillMedia(ctx, tx, env, c.Plans)
	}
	if err == nil && includeUses && len(c.Instances) > 0 {
		byID := make(map[string]*FoundationInstance, len(c.Instances))
		for i := range c.Instances {
			byID[c.Instances[i].ID] = &c.Instances[i]
		}
		err = store.EachRow(ctx, tx, func(rows *sql.Rows) error {
			var id string
			var use FoundationUse
			if err := rows.Scan(&id, &use.Product, &use.Service, pq.Array(&use.Keys)); err != nil {
				return err
			}
			if item := byID[id]; item != nil {
				item.Uses = append(item.Uses, use)
			}
			return nil
		}, `SELECT foundation_instance_id,product,service_name,array_agg(param_key ORDER BY param_key)
 FROM delivery_site_param_values WHERE environment_id=$1 AND foundation_instance_id IS NOT NULL AND NOT sensitive
 GROUP BY foundation_instance_id,product,service_name ORDER BY product,service_name`, env)
	}
	return
}
