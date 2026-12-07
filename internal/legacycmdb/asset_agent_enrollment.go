package legacycmdb

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"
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
	rows, err := tx.QueryContext(ctx, `SELECT id,payload->>'host_name',coalesce(payload->>'host_innerip','')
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
		var id, dbName, dbAddress string
		if err = rows.Scan(&id, &dbName, &dbAddress); err != nil {
			return "", err
		}
		candidate, parseErr := netip.ParseAddr(dbAddress)
		sameIP := parseErr == nil && candidate.Unmap() == expected.Unmap()
		if !strings.EqualFold(dbName, name) && !sameIP {
			continue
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
	_, err := tx.ExecContext(ctx, `UPDATE legacy_cmdb_documents SET payload=payload||jsonb_build_object(
 'status',true,'agent',true,'agent_status','true','last_updated_by',$4::text,'last_updated_date',$5::text)
 WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3`, hostKind, app, id, actor, stamp())
	return err
}
