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
}

var ErrCheckSource = errors.New("无法确认调测所需的版本或服务检查配置")

// LockVerificationChecks reads only the requested checks and connection
// declarations, using the same transaction as the new run. A version label is unique
// within a product. Supplied IDs must also agree with the label.
func LockVerificationChecks(ctx context.Context, tx *sql.Tx, product string, refs []CheckRef) (map[CheckRef]CheckDefinition, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if product == "" {
		return nil, ErrCheckSource
	}
	ids, labels, names := make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs))
	var byLabel pq.StringArray
	for i, r := range refs {
		ids[i], labels[i], names[i] = r.VersionID, r.Version, r.ServiceName
		if r.VersionID == "" {
			if r.Version == "" {
				return nil, ErrCheckSource
			}
			byLabel = append(byLabel, r.Version)
		}
	}
	rows, err := tx.QueryContext(ctx, `WITH available AS MATERIALIZED (
 SELECT id,version,coalesce(connections,'[]'::jsonb) AS connections
 FROM delivery_product_versions WHERE `+readyVersion+` AND product=$1
 AND (id=ANY($2::text[]) OR version=ANY($5::text[])) ORDER BY id FOR SHARE

)
SELECT q.ord,v.id,v.version,CASE WHEN coalesce(s.connection_name,'')<>'' OR coalesce(s.sql_file,'')<>'' THEN v.connections END,
 s.checks,coalesce(s.connection_name,'')
 FROM unnest($2::text[],$3::text[],$4::text[]) WITH ORDINALITY AS q(id,label,svc,ord)
 JOIN available v ON ((q.id<>'' AND v.id=q.id AND (q.label='' OR v.version=q.label))
                       OR (q.id='' AND v.version=q.label))
 JOIN delivery_version_services s ON s.version_id=v.id AND s.service_name=q.svc
 ORDER BY s.version_id,s.service_name FOR SHARE OF s`, product, ids, labels, names, byLabel)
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
		if json.Unmarshal(checks, &def.Checks) != nil || def.Checks == nil {
			return nil, ErrCheckSource
		}
		if len(connections) > 0 {
			var pv ProductVersion
			if json.Unmarshal(connections, &pv.Connections) != nil {
				return nil, ErrCheckSource
			}
			conn, ok := ResolveServiceConnection(pv, svc)
			if !ok {
				return nil, ErrCheckSource
			}
			def.Connection = conn
		}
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
