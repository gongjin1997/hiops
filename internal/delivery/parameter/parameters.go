package parameter

import (
	"context"
	"database/sql"
	"hiops/internal/recordformat"
	"strconv"
	"time"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
)

func putParameter(ctx context.Context, tx *sql.Tx, kind, id string, in wire.Object, user string, update, batch bool) error {
	now := time.Now().UnixMilli()
	var batchID, tag any
	if batch {
		batchID, tag = strconv.FormatInt(now, 10), "0"
	}
	if recordformat.Protected(wire.Str(in["keyValue"])) {
		tag = "1"
	}
	args := []any{id, wire.Str(in["keyName"]), preparation.Text(in["keyValue"]), kind, preparation.Text(in["appid"]), preparation.Text(in["mapping"]),
		now, batchID, tag, user, preparation.Text(in["description"])}
	if update {
		_, err := tx.ExecContext(ctx, `UPDATE delivery_parameter_versions SET key_name=$2,key_value=coalesce($3,key_value),
appid=coalesce(nullif($5,''),appid),mapping=coalesce(nullif($6,''),mapping),version_time=$7,batch_id=coalesce($8,batch_id),
encrypt_tag=coalesce($9,encrypt_tag),last_updated_by=coalesce(nullif($10,''),last_updated_by),last_updated_time=clock_timestamp(),
description=coalesce($11,description) WHERE id=$1 AND parameter_type=$4 AND version_tag='last'`, args...)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,appid,mapping,version_tag,
version_time,batch_id,encrypt_tag,created_by,created_time,last_updated_by,last_updated_time,description)
VALUES($1,$2,$3,$4,$5,$6,'last',$7,$8,$9,$10,clock_timestamp(),$10,clock_timestamp(),$11)`, args...)
	return err
}
