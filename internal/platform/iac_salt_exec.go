package platform

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacysystem"
)

func (s *Server) saltIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]legacyappmodel.IACNode, error) {
	if env != s.legacyProject() || app != s.legacyAppID() {
		return nil, nil
	}
	allowed, err := s.authorizeIACComponent(ctx, tx, actor)
	if err != nil || !allowed {
		return nil, err
	}
	saltAllowed, err := s.authorizeIACRoute(ctx, tx, actor, originalSaltAPI)
	if err != nil || !saltAllowed {
		return nil, err
	}
	var control string
	if err := tx.QueryRowContext(ctx, `SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='nodes'::pg_catalog.regclass`).Scan(&control); err != nil {
		return nil, err
	}
	matched := make(map[string]legacyappmodel.IACNode, len(names))
	for _, name := range names {
		if !validSaltSelector(name) {
			return nil, nil
		}
		found, err := legacysystem.SaltTargets(ctx, tx, control, env, app, name)
		if errors.Is(err, legacysystem.ErrSaltTargetAmbiguous) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if len(found) != 1 || found[0].Name != name {
			return nil, nil
		}
		t := found[0]
		matched[name] = legacyappmodel.IACNode{
			Address: t.IP,
			Binding: tokenDigest(strings.Join([]string{"salt", env, app, t.AssetID, t.Name, t.IP, t.Grant, strconv.FormatInt(t.Master.ID, 10), strconv.FormatInt(t.Master.Revision, 10), t.Minion}, "\x00")),
		}
	}
	return matched, nil
}
