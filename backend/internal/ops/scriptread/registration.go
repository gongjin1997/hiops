package scriptread

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/store"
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
// 编写脚本时按内容和语言选择执行账号，精准匹配优先于未指定账号的登记。
func ForTemplate(ctx context.Context, db *sql.DB, env, id, digest, kind, user string) (Registration, error) {
	if id == "" {
		rows, err := db.QueryContext(ctx, `SELECT id,coalesce(type,'shell'),execute_user FROM ops_scripts
 WHERE environment_id=$1 AND script_status='approved' AND lower(sha256)=$2 AND execute_user IN ('',$3)
 ORDER BY (execute_user=$3) DESC,registry_revision DESC,created_date DESC,id DESC`, env, digest, user)
		if err != nil {
			return Registration{}, err
		}
		defer rows.Close()
		var pickedKind, account string
		for rows.Next() {
			var candidate, language, u string
			if err := rows.Scan(&candidate, &language, &u); err != nil {
				return Registration{}, err
			}
			language = agentproto.CanonicalScriptType(language)
			if kind != "" && language != kind {
				continue
			}
			if id == "" {
				id, pickedKind, account = candidate, language, u
			} else if account == u && pickedKind != language {
				return Registration{}, httpx.Rejection("相同内容登记了多种脚本语言，请指定语言或选择脚本")
			}
		}
		if err := rows.Err(); err != nil {
			return Registration{}, err
		}
		if id == "" {
			return Registration{}, sql.ErrNoRows
		}
	}
	return lookup(ctx, db, env, id, false)
}

// ByID 锁住与所选登记共享节点执行身份的记录，按下发到 Agent 的顺序检查。
// 同一语言、执行账号和摘要只下发一份参数规则，不能再用已被替代的登记。
func ByID(ctx context.Context, tx *sql.Tx, env, id string) (Registration, error) {
	return lookup(ctx, tx, env, id, true)
}

func lookup(ctx context.Context, db store.Queryer, env, id string, lock bool) (Registration, error) {
	query := `SELECT id,script_name,coalesce(type,'shell'),execute_user,lower(sha256),
 CASE WHEN id=$2 THEN content END,CASE WHEN id=$2 THEN param_rules END,script_status,registry_revision
 FROM ops_scripts WHERE environment_id=$1 AND (lower(sha256),execute_user)=
 (SELECT lower(sha256),execute_user FROM ops_scripts WHERE environment_id=$1 AND id=$2)
 ORDER BY registry_revision DESC,created_date DESC,id DESC`
	if lock {
		query += " FOR SHARE"
	}
	rows, err := db.QueryContext(ctx, query, env, id)
	if err != nil {
		return Registration{}, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var row Registration
		var status string
		var content sql.NullString
		if err := rows.Scan(&row.ID, &row.Name, &row.Kind, &row.User, &row.Digest, &content, &row.Rules, &status, &row.Revision); err != nil {
			return Registration{}, err
		}
		row.Kind = agentproto.CanonicalScriptType(row.Kind)
		if row.ID != id {
			if status == Approved {
				seen[row.Kind] = true
			}
			continue
		}
		row.Content = content.String
		switch {
		case status != Approved:
			return Registration{}, httpx.Rejection(fmt.Sprintf("脚本当前状态为「%s」，尚未登记为可执行", StatusLabel(status)))
		case strings.TrimSpace(row.Content) == "" || agentproto.ScriptContentDigest(row.Content) != row.Digest:
			return Registration{}, ErrContentChanged
		case row.Kind != "shell" && row.Kind != "python":
			return Registration{}, httpx.Rejection("登记的脚本类型无效")
		case row.Revision < 1:
			return Registration{}, httpx.Rejection("脚本登记修订号无效")
		case seen[row.Kind]:
			return Registration{}, httpx.Rejection("该摘要对应的当前登记已变化，请重新选择脚本")
		default:
			return row, nil
		}
	}
	if err := rows.Err(); err != nil {
		return Registration{}, err
	}
	return Registration{}, sql.ErrNoRows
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
