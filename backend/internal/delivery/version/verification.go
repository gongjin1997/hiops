package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// CheckRef is the service version frozen in the plan.
type CheckRef struct {
	VersionID   string `json:"versionId"`
	Version     string `json:"version"`
	ServiceName string `json:"serviceName"`
	TargetKind  string `json:"targetKind"`
}

type CheckDefinition struct {
	Checks     []CheckSpec
	Connection ConnectionSpec
}

var ErrCheckSource = errors.New("无法确认调测所需的版本或服务检查配置")

// LockVerificationChecks reads only the requested checks and connection
// declarations in the same transaction as the new run.
func LockVerificationChecks(ctx context.Context, tx *sql.Tx, product string, refs []CheckRef) (map[CheckRef]CheckDefinition, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if product == "" {
		return nil, ErrCheckSource
	}
	ids, labels, names := make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs)), make(pq.StringArray, len(refs))
	for i, r := range refs {
		ids[i], labels[i], names[i] = r.VersionID, r.Version, r.ServiceName
		if r.VersionID == "" || r.Version == "" || r.TargetKind == "" {
			return nil, ErrCheckSource
		}
	}
	defs := make(map[CheckRef]CheckDefinition, len(refs))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var pos int
		var def CheckDefinition
		var connections, checks []byte
		var svc ServiceSpec
		if err := rows.Scan(&pos, &connections, &checks, &svc.Connection); err != nil {
			return err
		}
		if json.Unmarshal(checks, &def.Checks) != nil || def.Checks == nil {
			return ErrCheckSource
		}
		ref := refs[pos-1]
		for _, c := range def.Checks {
			if c.TargetKind != "" && c.TargetKind != "host" && c.TargetKind != "container" {
				return ErrCheckSource
			}
		}
		def.Checks = slices.DeleteFunc(def.Checks, func(c CheckSpec) bool { return !c.AppliesTo(ref.TargetKind) })
		if len(connections) > 0 {
			var pv ProductVersion
			if json.Unmarshal(connections, &pv.Connections) != nil {
				return ErrCheckSource
			}
			conn, ok := ResolveServiceConnection(pv, svc)
			if !ok {
				return ErrCheckSource
			}
			def.Connection = conn
		}
		defs[ref] = def
		return nil
	}, `WITH available AS MATERIALIZED (
 SELECT id,version,coalesce(connections,'[]'::jsonb) AS connections
 FROM delivery_product_versions WHERE `+readyVersion+` AND product=$1
 AND id=ANY($2::text[]) ORDER BY id FOR SHARE
)
SELECT q.ord,CASE WHEN coalesce(s.connection_name,'')<>'' OR coalesce(s.sql_file,'')<>'' THEN v.connections END,
 s.checks,coalesce(s.connection_name,'')
 FROM unnest($2::text[],$3::text[],$4::text[]) WITH ORDINALITY AS q(id,label,svc,ord)
 JOIN available v ON v.id=q.id AND v.version=q.label
 JOIN delivery_version_services s ON s.version_id=v.id AND s.service_name=q.svc
 ORDER BY s.version_id,s.service_name FOR SHARE OF s`, product, ids, labels, names)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if _, ok := defs[ref]; !ok {
			return nil, ErrCheckSource
		}
	}
	return defs, nil
}
