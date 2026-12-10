package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"
)

var ErrHostEnrollmentAsset = errors.New("当前应用的主机资产不存在、身份不唯一或已经变更")

// BindHostEnrollmentAsset locks the one asset that can authorize this host.
// These operations are called with the owning environment's CMDB tables on
// the platform transaction search path, so the approval and write are atomic.
func BindHostEnrollmentAsset(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	if err := catalogLock(ctx, tx, app); err != nil {
		return "", err
	}
	id, err := exactHostIdentity(ctx, tx, app, name, address)
	if err == nil && id == "" {
		err = ErrHostEnrollmentAsset
	}
	return id, err
}

func exactHostIdentity(ctx context.Context, tx *sql.Tx, app, name, address string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,payload->>'host_name',coalesce(payload->>'host_innerip',''),coalesce(payload->>'lifecycle_status',''),coalesce(payload->>'retired_at','')
 FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2
 AND (lower(payload->>'host_name')=lower($3) OR payload->>'host_innerip'=$4 OR strpos(payload->>'host_innerip',':')>0)
 ORDER BY id FOR NO KEY UPDATE`, hostKind, app, name, address)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	expected, _ := netip.ParseAddr(address)
	var matched string
	for rows.Next() {
		var id, dbName, dbAddress, lifecycle, retiredAt string
		if err = rows.Scan(&id, &dbName, &dbAddress, &lifecycle, &retiredAt); err != nil {
			return "", err
		}
		candidate, parseErr := netip.ParseAddr(dbAddress)
		sameIP := parseErr == nil && candidate.Unmap() == expected.Unmap()
		if !strings.EqualFold(dbName, name) && !sameIP {
			continue
		}
		if strings.EqualFold(lifecycle, HostLifecycleRetired) || retiredAt != "" {
			return "", ErrHostEnrollmentAsset
		}
		if matched != "" || dbName != name || !sameIP {
			return "", ErrHostEnrollmentAsset
		}
		matched = id
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	return matched, nil
}

func MarkHostEnrollmentObserved(ctx context.Context, tx *sql.Tx, app, id, actor string) error {
	return MarkHostEnrollmentObservedInProject(ctx, tx, app, app, id, actor)
}

func MarkHostEnrollmentObservedInProject(ctx context.Context, tx *sql.Tx, project, app, id, actor string) error {
	return MarkHostEnrollmentObservedWithNode(ctx, tx, project, app, id, "", "", actor)
}

func MarkHostEnrollmentObservedWithNode(ctx context.Context, tx *sql.Tx, project, app, id, nodeID, nodeEnv, actor string) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		hostKind, app, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	host["status"], host["agent"], host["agent_status"] = true, true, "true"
	if nodeID != "" {
		host["go_node_id"] = nodeID
	}
	if nodeEnv != "" {
		host["go_node_environment"] = nodeEnv
	}
	if host.Str("lifecycle_status") == "" || host.Str("lifecycle_status") == HostLifecyclePlanned {
		host["lifecycle_status"] = HostLifecycleActive
	}
	host["channel_type"] = computeHostChannelType(host)
	if project == "" {
		project = app
	}
	if _, _, _, err = ApplyRegionRulesToHostTx(ctx, tx, project, host, time.Now().UTC()); err != nil {
		return err
	}
	assetChanges(host, actor, false)
	return persist(ctx, tx, hostKind, host, true)
}
