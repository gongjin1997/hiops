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
}

// ByID 锁住与所选登记共享节点执行身份的记录，按下发到 Agent 的顺序检查。
// 同一语言、执行账号和摘要只下发一份参数规则，不能再用已被替代的登记。
func ByID(ctx context.Context, tx *sql.Tx, env, id string) (Registration, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,script_name,coalesce(type,'shell'),execute_user,lower(sha256),
 CASE WHEN id=$2 THEN content END,CASE WHEN id=$2 THEN param_rules END,script_status
 FROM ops_scripts WHERE environment_id=$1 AND (lower(sha256),execute_user)=
 (SELECT lower(sha256),execute_user FROM ops_scripts WHERE environment_id=$1 AND id=$2)
 ORDER BY registry_revision DESC,created_date DESC,id DESC FOR SHARE`, env, id)
	if err != nil {
		return Registration{}, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var row Registration
		var status string
		var content sql.NullString
		if err := rows.Scan(&row.ID, &row.Name, &row.Kind, &row.User, &row.Digest, &content, &row.Rules, &status); err != nil {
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
			return Registration{}, httpx.Rejection("脚本内容与登记时不一致")
		case row.Kind != "shell" && row.Kind != "python":
			return Registration{}, httpx.Rejection("登记的脚本类型无效")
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
