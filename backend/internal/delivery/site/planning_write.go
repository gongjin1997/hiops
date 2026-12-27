package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

type planWrite struct {
	envID, product, actorID string
	history                 []parameter.ParamHistoryItem
}

func (s *Service) writePlanInputsTx(ctx context.Context, tx *sql.Tx, envID string, req SavePlanRequest, pv *version.SitePlanVersion, actorID, actorName string) error {
	if len(req.Bindings) == 0 && len(req.Parameters) == 0 {
		return nil
	}
	// Existing rows and first inserts of this product share one lock. Read
	// prior values only after the previous writer has committed.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(json_build_array('site-plan', $1::text, $2::text)::text,0))`, envID, req.Product); err != nil {
		return err
	}
	w := planWrite{envID: envID, product: req.Product, actorID: actorID, history: make([]parameter.ParamHistoryItem, 0, len(req.Bindings)+len(req.Parameters))}
	if len(req.Bindings) > 0 {
		if err := w.writeBindingsTx(ctx, tx, req.VersionID, req.Bindings); err != nil {
			return err
		}
	}
	if len(req.Parameters) > 0 {
		if err := w.writeParametersTx(ctx, tx, s, req.Parameters, sensitiveSiteKeys(pv)); err != nil {
			return err
		}
	}
	actorName = strings.TrimSpace(actorName)
	if actorName == "" {
		actorName = actorID
	}
	for i := range w.history {
		row := &w.history[i]
		row.EnvID, row.ActorID, row.ActorName = envID, actorID, actorName
	}
	return parameter.InsertHistoryTx(ctx, tx, w.history)
}

func (w *planWrite) priorBindingsTx(ctx context.Context, tx *sql.Tx, bindings []ServiceBinding) (map[string]ServiceBinding, error) {
	names := make(pq.StringArray, len(bindings))
	for i, b := range bindings {
		names[i] = b.ServiceName
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,service_name,updated_at,replicas,spec FROM delivery_site_service_bindings
 WHERE env_id=$1 AND product=$2 AND service_name=ANY($3::text[]) ORDER BY service_name FOR UPDATE`, w.envID, w.product, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prior := make(map[string]ServiceBinding, len(bindings))
	for rows.Next() {
		var b ServiceBinding
		var raw []byte
		if err := rows.Scan(&b.ID, &b.ServiceName, &b.UpdatedAt, &b.Replicas, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &b.Spec); err != nil {
			return nil, err
		}
		prior[b.ServiceName] = b
	}
	return prior, rows.Err()
}

func (w *planWrite) writeBindingsTx(ctx context.Context, tx *sql.Tx, versionID string, bindings []ServiceBinding) error {
	prior, err := w.priorBindingsTx(ctx, tx, bindings)
	if err != nil {
		return err
	}
	for i := range bindings {
		b := &bindings[i]
		current, exists := prior[b.ServiceName]
		if (!b.UpdatedAt.IsZero() && !b.UpdatedAt.Equal(current.UpdatedAt)) || (b.ID != "" && b.ID != current.ID) {
			return errBindingChanged
		}
		action, previous := "create", ""
		if exists {
			b.ID = current.ID
			action, previous = "update", resourceRevision(current.Replicas, current.Spec)
		} else {
			b.ID = store.UID()
		}
		if next := resourceRevision(b.Replicas, b.Spec); next != "" && next != previous {
			w.history = append(w.history, parameter.ParamHistoryItem{Category: "spec", Scope: w.product, ServiceName: b.ServiceName, ParamKey: "工程规格与容量", Action: action, OldValue: previous, NewValue: next, Description: versionID})
		}
	}
	// now() is the transaction start, often before the lock wait. Never
	// regress the timestamp that clients use for optimistic concurrency.
	return w.execBatch(ctx, tx, `INSERT INTO delivery_site_service_bindings AS t(
 id,env_id,product,service_name,target_environment,hosts,dynamic_group_id,replicas,spec,port,work_path,updated_by,updated_at)
 SELECT id,$2,$3,"serviceName","targetEnvironment",coalesce(hosts,'[]'::jsonb),coalesce("dynamicGroupId",''),
 replicas,coalesce(spec,'{}'::jsonb),coalesce(port,0),coalesce("workPath",''),$4,clock_timestamp()
 FROM jsonb_to_recordset($1::jsonb) AS b(id text,"serviceName" text,"targetEnvironment" text,hosts jsonb,
 "dynamicGroupId" text,replicas integer,spec jsonb,port integer,"workPath" text)
 ON CONFLICT(env_id,product,service_name) DO UPDATE SET
 target_environment=EXCLUDED.target_environment,hosts=EXCLUDED.hosts,dynamic_group_id=EXCLUDED.dynamic_group_id,
 replicas=EXCLUDED.replicas,spec=EXCLUDED.spec,port=EXCLUDED.port,work_path=EXCLUDED.work_path,
 updated_by=EXCLUDED.updated_by,updated_at=greatest(clock_timestamp(),t.updated_at+interval '1 microsecond')
 WHERE t.id=EXCLUDED.id`, bindings, len(bindings))
}

type planParamRow struct {
	ID string `json:"id"`
	ParamValueInput
}

func (w *planWrite) priorParametersTx(ctx context.Context, tx *sql.Tx, inputs []ParamValueInput) (map[string]planParamRow, error) {
	scopes := make(pq.StringArray, len(inputs))
	services := make(pq.StringArray, len(inputs))
	keys := make(pq.StringArray, len(inputs))
	for i, p := range inputs {
		scopes[i], services[i], keys[i] = p.Scope, p.Service, p.Key
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,scope,service_name,param_key,value_text,sensitive FROM delivery_site_param_values
 WHERE env_id=$1 AND product=$2 AND (scope,service_name,param_key) IN
 (SELECT * FROM unnest($3::text[],$4::text[],$5::text[])) ORDER BY scope,service_name,param_key FOR UPDATE`, w.envID, w.product, scopes, services, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prior := make(map[string]planParamRow, len(inputs))
	for rows.Next() {
		var p planParamRow
		if err := rows.Scan(&p.ID, &p.Scope, &p.Service, &p.Key, &p.Value, &p.Sensitive); err != nil {
			return nil, err
		}
		prior[paramLookupKey(p.Scope, p.Service, p.Key)] = p
	}
	return prior, rows.Err()
}

func (w *planWrite) writeParametersTx(ctx context.Context, tx *sql.Tx, s *Service, inputs []ParamValueInput, protected map[string]bool) error {
	prior, err := w.priorParametersTx(ctx, tx, inputs)
	if err != nil {
		return err
	}
	changes := make([]planParamRow, 0, len(inputs))
	for _, p := range inputs {
		lookup := paramLookupKey(p.Scope, p.Service, p.Key)
		old, exists := prior[lookup]
		p.Sensitive = p.Sensitive || old.Sensitive || protected[lookup]
		// Preserve an existing protected value. On first promotion of a
		// non-sensitive value, seal the original rather than dropping it.
		if p.Sensitive && p.Value == "" {
			if !exists || old.Sensitive {
				continue
			}
			p.Value = old.Value
		}
		if p.Sensitive && p.Value != "" {
			p.Value, err = s.encryptSecret(w.envID+":"+w.product+":"+p.Key, p.Value)
			if err != nil {
				return fmt.Errorf("加密密文参数 %s 失败: %w", p.Key, err)
			}
		}
		row := planParamRow{ID: old.ID, ParamValueInput: p}
		action := "update"
		if !exists {
			row.ID = store.UID()
			action = "create"
		}
		changes = append(changes, row)
		w.history = append(w.history, parameter.ParamHistoryItem{
			Category: "site_plan", Scope: p.Scope, ServiceName: p.Service, ParamKey: p.Key, Action: action,
			OldValue: old.Value, NewValue: p.Value, Sensitive: p.Sensitive, Description: w.product,
		})
	}
	if len(changes) == 0 {
		return nil
	}
	return w.execBatch(ctx, tx, `INSERT INTO delivery_site_param_values AS t(
 id,env_id,product,scope,service_name,param_key,value_text,sensitive,updated_by,updated_at)
 SELECT id,$2,$3,scope,coalesce(service,''),key,value,coalesce(sensitive,false),$4,clock_timestamp()
 FROM jsonb_to_recordset($1::jsonb) AS p(id text,scope text,service text,key text,value text,sensitive boolean)
 ON CONFLICT(env_id,product,scope,service_name,param_key) DO UPDATE SET
 value_text=EXCLUDED.value_text,sensitive=EXCLUDED.sensitive,updated_by=EXCLUDED.updated_by,
 updated_at=greatest(clock_timestamp(),t.updated_at+interval '1 microsecond')
 WHERE t.id=EXCLUDED.id`, changes, len(changes))
}

func (w *planWrite) execBatch(ctx context.Context, tx *sql.Tx, query string, rows any, n int) error {
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, query, string(data), w.envID, w.product, w.actorID)
	return requireSiteWrites(result, err, n)
}
