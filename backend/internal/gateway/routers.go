package gateway

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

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
	var out GatewayRouterList
	if !s.readGateway(w, r, "", func(tx *sql.Tx) error {
		var err error
		out.Items, err = store.Rows(ctx, tx, func(row *sql.Rows, item *UnifiedRouterView) error {
			return item.scan(row.Scan)
		}, "SELECT "+routerColumns+" FROM gateway_rules WHERE environment_id=$1 AND rule_kind='router' ORDER BY name,id", r.PathValue("environment"))
		return err
	}) {
		return
	}
	out.Total = len(out.Items)
	httpx.WriteJSON(w, http.StatusOK, out)
}

// Rule saves hold a share lock on their selected router. Lock first, then
// read references in a fresh statement so a concurrent save cannot be missed.
func checkRouterRemoval(ctx context.Context, tx *sql.Tx, env, id string, deleting bool) error {
	var current bool
	if err := tx.QueryRowContext(ctx, "SELECT is_default FROM gateway_rules WHERE environment_id=$1 AND rule_kind='router' AND id=$2 FOR UPDATE", env, id).Scan(&current); err != nil {
		return err
	}
	if !current && !deleting {
		return nil
	}
	var pinned, following bool
	if err := tx.QueryRowContext(ctx, `
SELECT $3::boolean AND EXISTS(SELECT 1 FROM gateway_rules WHERE environment_id=$1 AND rule_kind='api' AND router_id=$2),
       $4::boolean AND EXISTS(SELECT 1 FROM gateway_rules WHERE environment_id=$1 AND rule_kind='api' AND router_id='default')`, env, id, deleting, current).Scan(&pinned, &following); err != nil {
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
		in, ok = decodeRouterInput(w, r, id, !creating)
		if !ok {
			return
		}
	}
	c := gatewayChange{
		actor: actor.ID, minimum: minimum,
		denied: "无权维护接口路由", missing: "路由不存在",
		action: "gateway.router.update", target: in.Name,
	}
	status := http.StatusOK
	var saved UnifiedRouterView
	if !s.writeGateway(w, r, &c, func(tx *sql.Tx) error {
		if creating {
			id = store.UID()
			c.action, status = "gateway.router.create", http.StatusCreated
		} else if !in.IsDefault {
			if err := checkRouterRemoval(ctx, tx, env, id, deleting); err != nil {
				return err
			}
		}
		if deleting {
			c.action, c.target = "gateway.router.delete", id
			return store.RequireOne(tx.ExecContext(ctx, "DELETE FROM gateway_rules WHERE environment_id=$1 AND rule_kind='router' AND id=$2", env, id))
		}
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false, updated_by=$3, updated_at=clock_timestamp()
WHERE environment_id=$1 AND rule_kind='router' AND is_default AND id<>$2`, env, id, actor.ID); err != nil {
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
UPDATE gateway_rules SET name=$3, url_type=$4, domain_name=$5, is_default=$6, updated_by=$7, updated_at=clock_timestamp()
WHERE environment_id=$1 AND rule_kind='router' AND id=$2 RETURNING `+routerColumns, env, id, in.Name, in.URLType, in.DomainName, in.IsDefault, actor.ID).Scan)
	}) {
		return
	}
	if deleting {
		httpx.WriteJSON(w, status, map[string]any{"deleted": true, "id": id})
		return
	}
	httpx.WriteJSON(w, status, saved)
}
