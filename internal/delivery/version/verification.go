package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/lib/pq"
)

// CheckRef is the service version frozen in the plan. Older inventory
// entries sometimes identify a version only by its label.
type CheckRef struct {
	VersionID, Version, ServiceName string
}

type CheckDefinition struct {
	VersionID, Version string
	Checks             []CheckSpec
	Connection         ConnectionSpec
	Declared           bool
}

var ErrCheckSource = errors.New("无法确认调测所需的版本或服务检查配置")

// LockVerificationChecks reads only the requested checks and connection
// declarations, using the same transaction as the new run. As with plan
// registration, a label alone must match exactly one visible version.
func LockVerificationChecks(ctx context.Context, tx *sql.Tx, envID, product string, refs []CheckRef) (map[CheckRef]CheckDefinition, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if envID == "" || product == "" {
		return nil, ErrCheckSource
	}
	ids, labels, names := make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs))
	var legacy pq.StringArray
	for i, r := range refs {
		ids[i], labels[i], names[i] = r.VersionID, r.Version, r.ServiceName
		if r.VersionID == "" {
			if r.Version == "" {
				return nil, ErrCheckSource
			}
			legacy = append(legacy, r.Version)
		}
	}
	rows, err := tx.QueryContext(ctx, `WITH available AS MATERIALIZED (
 SELECT id,version,coalesce(connections,'[]'::jsonb) AS connections
 FROM delivery_product_versions WHERE `+environmentVersionFilter+` AND product=$2
 AND (id=ANY($3::text[]) OR version=ANY($6::text[])) ORDER BY id FOR SHARE
), legacy AS (
 SELECT version,min(id) AS id FROM available WHERE version=ANY($6::text[])
 GROUP BY version HAVING count(*)=1
)
SELECT q.ord,v.id,v.version,v.connections,s.checks,coalesce(s.connection_name,'')
 FROM unnest($3::text[],$4::text[],$5::text[]) WITH ORDINALITY AS q(id,label,svc,ord)
 LEFT JOIN legacy l ON q.id='' AND l.version=q.label
 JOIN available v ON v.id=coalesce(nullif(q.id,''),l.id) AND (q.label='' OR v.version=q.label)
 JOIN delivery_version_services s ON s.version_id=v.id AND s.service_name=q.svc
 ORDER BY s.version_id,s.service_name FOR SHARE OF s`, envID, product, ids, labels, names, legacy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := make(map[CheckRef]CheckDefinition, len(refs))
	for rows.Next() {
		var pos int
		var def CheckDefinition
		var connections, checks []byte
		var svc ServiceSpec
		if err := rows.Scan(&pos, &def.VersionID, &def.Version, &connections, &checks, &svc.Connection); err != nil {
			return nil, err
		}
		var pv ProductVersion
		if json.Unmarshal(checks, &def.Checks) != nil || def.Checks == nil || json.Unmarshal(connections, &pv.Connections) != nil {
			return nil, ErrCheckSource
		}
		def.Connection, def.Declared = ResolveServiceConnection(pv, svc)
		defs[refs[pos-1]] = def
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if _, ok := defs[ref]; !ok {
			return nil, ErrCheckSource
		}
	}
	return defs, nil
}
