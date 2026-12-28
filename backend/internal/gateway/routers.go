package gateway

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

var routerNamePattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._-]+$`)
var routerDomainPattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}A-Za-z0-9_.:/-]+$`)

func validRouterDomain(domain string) bool {
	if !routerDomainPattern.MatchString(domain) {
		return false
	}
	u, err := url.Parse("https://" + domain)
	if err != nil || u.Hostname() == "" || strings.Contains(u.Hostname(), ":") || strings.Contains(u.Hostname(), "..") || strings.HasSuffix(u.Host, ":") || (u.Path != "" && !cleanDestination(u.Path)) {
		return false
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		return err == nil && n > 0
	}
	return true
}

const routerColumns = "id, name, url_type, domain_name, is_default, enabled, created_at, updated_at"

func (r *UnifiedRouterView) scan(scan func(...any) error) error {
	return scan(&r.ID, &r.Name, &r.URLType, &r.DomainName, &r.IsDefault, &r.Enabled, &r.CreatedAt, &r.UpdatedAt)
}

func (s *NativeService) listRoutersAPI(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	out := GatewayRouterList{Items: []UnifiedRouterView{}}
	err = s.runEnvTx(ctx, tx, r.PathValue("environment"), false, func(_ string) error {
		rows, err := tx.QueryContext(ctx, "SELECT "+routerColumns+" FROM gateway_rules WHERE rule_kind='router' ORDER BY name,id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item UnifiedRouterView
			if err = item.scan(rows.Scan); err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return rows.Err()
	})
	if err != nil && !errors.Is(err, ErrEnvNotInitialized) {
		httpx.InternalError(w, err)
		return
	}
	out.Total = len(out.Items)
	httpx.WriteJSON(w, http.StatusOK, out)
}

// Rule saves hold a share lock on their selected router. Lock first, then
// read references in a fresh statement so a concurrent save cannot be missed.
func checkRouterRemoval(ctx context.Context, tx *sql.Tx, id string, deleting bool) error {
	var current bool
	if err := tx.QueryRowContext(ctx, "SELECT is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1 FOR UPDATE", id).Scan(&current); err != nil {
		return err
	}
	if !current && !deleting {
		return nil
	}
	var pinned, following bool
	if err := tx.QueryRowContext(ctx, `
SELECT $2::boolean AND EXISTS(SELECT 1 FROM gateway_rules WHERE rule_kind='api' AND router_id=$1),
       $3::boolean AND EXISTS(SELECT 1 FROM gateway_rules WHERE rule_kind='api' AND router_id='default')`, id, deleting, current).Scan(&pinned, &following); err != nil {
		return err
	}
	if pinned {
		return &httpx.ReleaseError{Status: 409, Message: "该路由仍被接口规则引用，无法删除"}
	}
	if following {
		return &httpx.ReleaseError{Status: 409, Message: "有接口正在跟随默认路由，请先将其他路由设为默认"}
	}
	return nil
}

func (s *NativeService) writeRouterAPI(w http.ResponseWriter, r *http.Request) {
	const minimum = perm.LevelOperate
	actor, ok := s.ProjectAuth(w, r, minimum)
	if !ok {
		return
	}
	ctx, env, id := r.Context(), r.PathValue("environment"), strings.TrimSpace(r.PathValue("id"))
	creating, deleting := r.Method == http.MethodPost, r.Method == http.MethodDelete
	var in RouterInput
	if !deleting {
		input, fe, skip, ok := decodeRouterInput(w, r)
		if !ok {
			return
		}
		validateRouterInputFields(&fe, id, input, !creating, skip)
		if fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		in = input
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.AuthorizeChange(ctx, tx, env, actor.ID, minimum, &httpx.ReleaseError{Status: 403, Message: "无权维护接口路由"}); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	action, target, status := "update", in.Name, http.StatusOK
	var saved UnifiedRouterView
	err = s.runEnvTx(ctx, tx, env, creating, func(_ string) error {
		if creating {
			id = store.UID()
			action, status = "create", http.StatusCreated
		} else if !in.IsDefault {
			if err := checkRouterRemoval(ctx, tx, id, deleting); err != nil {
				return err
			}
		}
		if deleting {
			action, target = "delete", id
			_, err := tx.ExecContext(ctx, "DELETE FROM gateway_rules WHERE rule_kind='router' AND id=$1", id)
			return err
		}
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false, updated_by=$2, updated_at=clock_timestamp()
WHERE rule_kind='router' AND is_default AND id<>$1`, id, actor.ID); err != nil {
				return err
			}
		}
		if creating {
			return saved.scan(tx.QueryRowContext(ctx, `
INSERT INTO gateway_rules (id, environment_id, rule_kind, name, url_type, domain_name, is_default, created_by, updated_by)
VALUES ($1,$2,'router',$3,$4,$5,$6,$7,$7)
RETURNING `+routerColumns, id, env, in.Name, in.URLType, in.DomainName, in.IsDefault, actor.ID).Scan)
		}
		return saved.scan(tx.QueryRowContext(ctx, `
UPDATE gateway_rules SET name=$2, url_type=$3, domain_name=$4, is_default=$5, updated_by=$6, updated_at=clock_timestamp()
WHERE rule_kind='router' AND id=$1 RETURNING `+routerColumns, id, in.Name, in.URLType, in.DomainName, in.IsDefault, actor.ID).Scan)
	})
	if errors.Is(err, ErrEnvNotInitialized) || errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "路由不存在")
		return
	}
	if err != nil {
		gatewayDBError(w, err)
		return
	}
	if err = audit.Record(ctx, tx, env, actor.ID, "gateway.router."+action, target); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if deleting {
		httpx.WriteJSON(w, status, map[string]any{"deleted": true, "id": id})
		return
	}
	httpx.WriteJSON(w, status, saved)
}
