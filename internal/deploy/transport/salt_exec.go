package transport

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	deploy "hiops/internal/deploy/contract"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/store"
)

func (s *Service) SaltIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]deploy.IACNode, error) {
	if env != s.LegacyProject() || app != s.LegacyAppID() {
		return nil, nil
	}
	allowed, err := s.AuthorizeIACComponent(ctx, tx, actor)
	if err != nil || !allowed {
		return nil, err
	}
	saltAllowed, err := s.AuthorizeIACRoute(ctx, tx, actor, saltjob.OriginalSaltAPI)
	if err != nil || !saltAllowed {
		return nil, err
	}
	var control string
	if err := tx.QueryRowContext(ctx, `SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='node_agents'::pg_catalog.regclass`).Scan(&control); err != nil {
		return nil, err
	}
	matched := make(map[string]deploy.IACNode, len(names))
	for _, name := range names {
		if !saltjob.ValidSaltSelector(name) {
			return nil, nil
		}
		found, err := salt.SaltTargets(ctx, tx, control, env, app, name)
		if errors.Is(err, salt.ErrSaltTargetAmbiguous) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if len(found) != 1 || found[0].Name != name {
			return nil, nil
		}
		t := found[0]
		matched[name] = deploy.IACNode{
			Address: t.IP,
			Binding: store.TokenDigest(strings.Join([]string{"salt", env, app, t.AssetID, t.Name, t.IP, t.Grant, strconv.FormatInt(t.Master.ID, 10), strconv.FormatInt(t.Master.Revision, 10), t.Minion}, "\x00")),
		}
	}
	return matched, nil
}
