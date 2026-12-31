package scriptread

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

// Registration 仅在派发前使用。不要把脚本正文与参数声明写入执行回执。
type Registration struct {
	ID, Name, Kind, User, Digest, Content string
	Rules                                 []byte
	Revision                              int64
}

func (r Registration) Binding() agentproto.ScriptBinding {
	return agentproto.BindScript(r.ID, r.Revision, r.Kind, r.Digest)
}

const ErrContentChanged httpx.Rejection = "脚本内容与登记时不一致"

// ForTemplate 在保存模板或生成执行计划时读取登记，不持有执行锁。
func ForTemplate(ctx context.Context, db *sql.DB, env, id string) (Registration, error) {
	return read(db.QueryRowContext(ctx, byID, env, id))
}

const byID = `SELECT id,script_name,coalesce(type,'shell'),execute_user,lower(sha256),coalesce(content,''),param_rules,
 script_status,registry_revision FROM ops_scripts WHERE environment_id=$1 AND id=$2`

// ByID 同一份内容可供多个产品和版本使用，登记编号决定账号和参数规则。
func ByID(ctx context.Context, tx *sql.Tx, env, id string) (Registration, error) {
	return read(tx.QueryRowContext(ctx, byID+" FOR SHARE", env, id))
}

func read(src *sql.Row) (Registration, error) {
	var row Registration
	var status string
	if err := src.Scan(&row.ID, &row.Name, &row.Kind, &row.User, &row.Digest, &row.Content, &row.Rules, &status, &row.Revision); err != nil {
		return Registration{}, err
	}
	row.Kind = agentproto.CanonicalScriptType(row.Kind)
	switch {
	case status != Approved:
		return Registration{}, httpx.Rejection(fmt.Sprintf("脚本当前状态为「%s」，尚未登记为可执行", StatusLabel(status)))
	case strings.TrimSpace(row.Content) == "" || agentproto.ScriptContentDigest(row.Content) != row.Digest:
		return Registration{}, ErrContentChanged
	case !row.Binding().Valid():
		return Registration{}, httpx.Rejection("脚本登记的编号、修订号或脚本类型无效")
	default:
		return row, nil
	}
}

func ResolveCommand(ctx context.Context, tx *sql.Tx, env, digest, id, name, kind, account string) (Registration, error) {
	if id == "" || name == "" || kind == "" || digest == "" {
		return Registration{}, sql.ErrNoRows
	}
	row, err := ByID(ctx, tx, env, id)
	if _, invalid := errors.AsType[httpx.Rejection](err); invalid {
		return Registration{}, sql.ErrNoRows
	}
	if err != nil {
		return Registration{}, err
	}
	if row.Name != name || row.Digest != digest || row.Kind != agentproto.CanonicalScriptType(kind) || row.User != "" && row.User != account {
		return Registration{}, sql.ErrNoRows
	}
	return row, nil
}
