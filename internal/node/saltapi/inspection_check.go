package saltapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/node/salt"
)

// Validate the complete batch before reading any master, and again before
// file checks and publication. Never move an observation to a new owner.
func (i inspection) resolve(r *http.Request) ([]*host, error) {
	if err := i.authorize(r); err != nil {
		return nil, err
	}
	db, app, err := i.OpenEnvDB(r.Context(), i.env)
	if err != nil {
		return nil, err
	}
	if db != i.db || app != i.app {
		return nil, changed
	}
	ids := make([]string, len(i.Targets))
	for j, t := range i.Targets {
		ids[j] = t.AssetID
	}
	hosts, _, err := i.assets(r.Context(), "", len(ids), ids)
	if err != nil {
		return nil, err
	}
	indexed := map[string]*host{}
	for _, h := range hosts {
		indexed[h.Asset] = h
	}
	for j, t := range i.Targets {
		h := indexed[t.AssetID]
		if h == nil {
			return nil, denied
		}
		if h.Blocked != "" || h.Binding != t.Binding {
			return nil, changed
		}
		if i.File != nil && h.Channel != "salt" {
			return nil, &httpx.ReleaseError{Status: 403, Message: "文件核对仅支持已授权的 Salt 主机"}
		}
		hosts[j] = h
	}
	if i.File != nil {
		for _, h := range hosts {
			if i.File.Rule == "" {
				h.path = i.File.Path
				h.digest = strings.ToLower(strings.TrimPrefix(i.File.Digest, "sha256:"))
				continue
			}
			var source string
			err = i.db.QueryRowContext(r.Context(), `SELECT source,destination,sha256 FROM node_salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND grant_id::text=$3 AND master_revision=$4 AND rule_version::text=$5`, i.app, h.Asset, h.target.Grant, h.target.Master.Revision, i.File.Rule).Scan(&source, &h.path, &h.digest)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &httpx.ReleaseError{Status: 409, Message: "受管文件规则已失效，请重新选择"}
			}
			if err != nil {
				return nil, err
			}
			if !salt.ValidSaltFileRule(source, h.path, h.digest) {
				return nil, changed
			}
		}
	}
	return hosts, nil
}

// A maximum of 32 exact targets share one deadline and one request-local
// backend. Leave time for the final access check after a slow upstream.
func (i inspection) check(r *http.Request, out map[string]any) error {
	hosts, err := i.resolve(r)
	if err != nil {
		return err
	}
	backend := salt.NewSaltBackend(i.env, i.CredentialKey)
	if i.InspectionBackend != nil {
		backend = i.InspectionBackend(i.env, i.CredentialKey)
	}
	ctx, cancel := context.WithDeadline(r.Context(), i.now.Add(18*time.Second))
	defer cancel()
	items := make([]SaltInspectionFinding, len(hosts))
	var group sync.WaitGroup
	for j, h := range hosts {
		items[j] = h.SaltInspectionFinding
		items[j].FileStatus = "unchecked"
		if h.Channel == "agent" {
			items[j].Status = h.agentStatus
			continue
		}
		group.Go(func() {
			status, err := backend.InspectMinion(ctx, &h.target, h.v1)
			if err != nil {
				items[j].Status, items[j].Reason = "unchecked", "主控应答未确认，请复核登记与连接"
				return
			}
			items[j].Status = status
		})
	}
	group.Wait()
	confirm := func() error {
		current, err := i.resolve(r)
		if err != nil {
			return err
		}
		for j, h := range current {
			if h.path != hosts[j].path || h.digest != hosts[j].digest {
				return changed
			}
			if h.Channel == "agent" {
				items[j].Status = h.agentStatus
			}
		}
		return nil
	}
	if err = confirm(); err != nil {
		return err
	}
	if i.File != nil {
		for j, h := range hosts {
			if items[j].Status != "ok" {
				continue
			}
			group.Go(func() {
				match, err := backend.InspectFileDigest(ctx, h.target, h.path, h.digest)
				switch {
				case err != nil:
					items[j].Reason = "未取得文件核对依据，请复核路径、规则与主控应答"
				case match:
					items[j].FileStatus = "match"
				default:
					items[j].FileStatus = "mismatch"
				}
			})
		}
		group.Wait()
		if err = confirm(); err != nil {
			return err
		}
	}
	out["items"], out["total"] = items, len(items)
	return nil
}
