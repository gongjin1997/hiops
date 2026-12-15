package robot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"

	"hiops/internal/notification/channelinput"
)

// Reservations are shared across workers, instances and channels targeting
// the same robot. Persist only the hash of its identity, never the URL.
func recipient(kind string, u *url.URL) string {
	key := strings.TrimRight(u.Path, "/")
	switch kind {
	case channelinput.KindWeCom:
		if id := u.Query().Get("key"); id != "" {
			key = id
		}
	case channelinput.KindDingTalk:
		if id := u.Query().Get("access_token"); id != "" {
			key = id
		}
	}
	h := sha256.Sum256([]byte(kind + "\x00" + key))
	return hex.EncodeToString(h[:])
}

func Reserve(ctx context.Context, db *sql.DB, kind string, u *url.URL) (bool, error) {
	if channelinput.RobotHost(kind) == "" || u == nil || channelinput.MaskWebhookURL(u.String()) != channelinput.RobotHost(kind) {
		return false, errors.New("机器人地址无效")
	}
	key := recipient(kind, u)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "notification-robot:"+key); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM notification_robot_slots WHERE reserved_at<=statement_timestamp()-interval '1 minute'`); err != nil {
		return false, err
	}
	minute, second := 20, 20
	if kind == channelinput.KindFeishu {
		minute, second = 100, 5
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO notification_robot_slots(recipient,reserved_at)
 SELECT $1,statement_timestamp() FROM notification_robot_slots WHERE recipient=$1
 HAVING count(*)<$2 AND count(*) FILTER (WHERE reserved_at>statement_timestamp()-interval '1 second')<$3`, key, minute, second)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return count == 1, tx.Commit()
}
