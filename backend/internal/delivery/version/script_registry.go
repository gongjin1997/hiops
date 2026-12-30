package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type scriptKey struct{ version, name string }

type scriptLink struct {
	id, digest string
	reused     bool
}

type registryScript struct {
	id, name, kind, user string
	rules                map[string]string
	invalid              bool
}

func scriptKind(kind string) string {
	if strings.TrimSpace(kind) == "" {
		return "shell"
	}
	return agentproto.CanonicalScriptType(kind)
}

// Dispatch selects the most recent approved row by digest. The
// signed registry deduplicates by digest, type AND account. Check both:
// two identities cannot safely be resolved by picking the newest one.
func (t registrationTarget) snapshot(ctx context.Context, tx *sql.Tx, versions []ProductVersion, write bool) (map[scriptKey]scriptLink, map[string]registryScript, error) {
	var ids, digests pq.StringArray
	for _, pv := range versions {
		if len(pv.Scripts) == 0 {
			continue
		}
		ids = append(ids, pv.ID)
		for _, sc := range pv.Scripts {
			digests = append(digests, strings.ToLower(sc.SHA256))
		}
	}
	if len(ids) == 0 {
		return nil, nil, nil
	}
	links := make(map[scriptKey]scriptLink)
	scripts := make(map[string]registryScript)
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var key scriptKey
		var link scriptLink
		if err := rows.Scan(&key.version, &key.name, &link.id, &link.digest, &link.reused); err != nil {
			return err
		}
		links[key] = link
		return nil
	}, `SELECT version_id,script_name,ops_script_id,lower(sha256),reused_existing
 FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=ANY($2)`, t.env, ids)
	if err != nil {
		return nil, nil, err
	}
	err = store.InEnvironment(ctx, tx, t.env, func() error {
		query := `SELECT id,coalesce(script_name,''),lower(sha256),coalesce(type,'shell'),coalesce(execute_user,''),
  coalesce(script_status,''),coalesce(content,''),param_rules FROM ops_scripts
  WHERE lower(sha256)=ANY($1)
  ORDER BY registry_revision DESC,created_date DESC,id DESC`
		if write {
			query += " FOR SHARE"
		}
		return store.EachRow(ctx, tx, func(rows *sql.Rows) error {
			var row registryScript
			var digest, status, content string
			var rules []byte
			if err := rows.Scan(&row.id, &row.name, &digest, &row.kind, &row.user, &status, &content, &rules); err != nil {
				return err
			}
			row.kind = agentproto.CanonicalScriptType(row.kind)
			row.invalid = status != ops.ScriptStatusApproved || row.id == "" || row.name == "" ||
				(row.kind != "shell" && row.kind != "python") || (row.user != "" && !executionAccount.MatchString(row.user)) ||
				strings.TrimSpace(content) == "" || agentproto.ScriptContentDigest(content) != digest ||
				json.Unmarshal(rules, &row.rules) != nil || row.rules == nil
			if latest, ok := scripts[digest]; ok {
				if status == ops.ScriptStatusApproved && (latest.user != row.user || latest.kind != row.kind) {
					latest.invalid = true
					scripts[digest] = latest
				}
				return nil
			}
			scripts[digest] = row
			return nil
		}, query, digests)
	})
	return links, scripts, err
}

func (r registryScript) matches(sc ScriptEntry, rules map[string]string) bool {
	return !r.invalid && r.id != "" && r.kind == scriptKind(sc.Type) &&
		strings.EqualFold(agentproto.ScriptContentDigest(sc.Content), sc.SHA256) && maps.Equal(r.rules, rules)
}

func (l scriptLink) matches(sc ScriptEntry, r registryScript) bool {
	return l.id == r.id && strings.EqualFold(l.digest, sc.SHA256)
}

var invalidNameChar = regexp.MustCompile(`[^一-龥a-zA-Z0-9_.-]`)

// The display prefix is bounded in characters, not bytes. The suffix binds
// the complete original name, version and digest. A collision fails closed.
func registryName(pv ProductVersion, sc ScriptEntry) string {
	prefix := []rune(invalidNameChar.ReplaceAllString(sc.Name, "_"))
	key := strings.Join([]string{pv.Product, pv.Version, sc.Name, strings.ToLower(sc.SHA256)}, "\x00")
	return string(prefix[:min(len(prefix), 15)]) + "-" + store.TokenDigest(key)[:16]
}

func scriptRequest(pv ProductVersion, sc ScriptEntry, rules map[string]string, user string) ops.OpsScriptMutationRequest {
	return ops.OpsScriptMutationRequest{
		Name: registryName(pv, sc), Description: "产品版本脚本 " + pv.Product + "@" + pv.Version + " (" + sc.Service + ")",
		Type: scriptKind(sc.Type), Content: sc.Content, ParamRules: rules, ExecuteUser: user,
	}
}

// All uses of a digest in one version must be dispatchable under the same rules.
// The environment policy and the chosen account are checked only at registration.
func (m *ManifestV2) validateScriptRules() error {
	pv := ProductVersion{Product: m.Product, Version: m.Version}
	seen := make(map[string]ops.OpsScriptMutationRequest, len(m.Scripts))
	for _, sc := range m.Scripts {
		req := scriptRequest(pv, sc, ComputeScriptParamRules(sc, m.Parameters), "")
		if fe := req.Normalize(); fe.Any() {
			return httpx.Rejection(fmt.Sprintf("版本脚本 %s 无效，%s", sc.Name, fe.Error()))
		}
		if prev, ok := seen[sc.SHA256]; ok && (prev.Type != req.Type || !maps.Equal(prev.ParamRules, req.ParamRules)) {
			return httpx.Rejection(fmt.Sprintf("版本脚本 %s 与同内容脚本的类型或参数规则不一致", sc.Name))
		}
		seen[sc.SHA256] = req
	}
	return nil
}

func (t registrationTarget) create(ctx context.Context, tx *sql.Tx, pv ProductVersion, sc ScriptEntry, rules map[string]string, user, actor string) (registryScript, error) {
	in := scriptRequest(pv, sc, rules, user)
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE script_name=$1)`, in.Name).Scan(&exists); err != nil {
		return registryScript{}, err
	}
	if exists {
		return registryScript{}, errRegistrationConflict
	}
	rec, err := ops.CreateScriptTx(ctx, tx, t.env, actor, in)
	if err != nil {
		var invalid *httpx.ReleaseError
		if errors.As(err, &invalid) {
			return registryScript{}, errInvalidScript
		}
		return registryScript{}, err
	}
	row := registryScript{id: rec.ID, name: rec.Name, kind: rec.Type, user: rec.ExecuteUser, rules: rec.ParamRules}
	if rec.Status != ops.ScriptStatusApproved || rec.DigestMismatch || rec.ExecuteUser != user || rec.Name != in.Name || !row.matches(sc, rules) {
		return registryScript{}, errRegistrationConflict
	}
	return row, nil
}

func (t registrationTarget) register(ctx context.Context, tx *sql.Tx, pv ProductVersion, actor registrationActor) error {
	if err := t.lock(ctx, tx, actor); err != nil {
		return err
	}
	return t.registerLocked(ctx, tx, []ProductVersion{pv}, actor, nil)
}

func (t registrationTarget) registerLocked(ctx context.Context, tx *sql.Tx, versions []ProductVersion, actor registrationActor, identities map[string]string) error {
	links, scripts, err := t.snapshot(ctx, tx, versions, true)
	if err != nil || links == nil {
		return err
	}
	return store.InEnvironment(ctx, tx, t.env, func() error {
		for _, pv := range versions {
			var added, digests, ids pq.StringArray
			var reused pq.BoolArray
			registered := 0
			seen := map[string]bool{}
			for _, sc := range pv.Scripts {
				digest := strings.ToLower(sc.SHA256)
				if agentproto.ScriptContentDigest(sc.Content) != digest {
					return errInvalidScript
				}
				rules := ComputeScriptParamRules(sc, pv.Parameters)
				row, found := scripts[digest]
				user := t.request.ExecuteUser
				if found {
					if row.invalid || row.kind != scriptKind(sc.Type) || (user != "" && user != row.user) {
						return errRegistrationConflict
					}
					user = row.user
				}
				if identities != nil {
					if previous, ok := identities[digest]; ok && previous != user {
						return errRegistrationConflict
					}
					identities[digest] = user
				}
				reuse := row.matches(sc, rules)
				if link, ok := links[scriptKey{pv.ID, sc.Name}]; ok {
					// A stale link must never silently recreate a deleted/revoked row.
					if !reuse || !link.matches(sc, row) {
						return errRegistrationConflict
					}
					seen[digest] = true
					continue
				}
				if !reuse {
					// A new version can add a B01 parameter revision under the same
					// identity. Two rules for one digest in this batch are ambiguous.
					if seen[digest] {
						return errRegistrationConflict
					}
					created, err := t.create(ctx, tx, pv, sc, rules, user, actor.id)
					if err != nil {
						return err
					}
					row = created
					scripts[digest] = row
					registered++
				}
				seen[digest] = true
				digests = append(digests, digest)
				ids = append(ids, row.id)
				reused = append(reused, reuse)
				added = append(added, sc.Name)
			}
			if len(added) == 0 {
				continue
			}
			comment := t.request.Comment
			if comment == "" {
				comment = "产品版本自动登记 " + pv.Product + "@" + pv.Version
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_script_links
 (environment_id,version_id,script_name,sha256,ops_script_id,reused_existing)
 SELECT $1,$2,* FROM unnest($3::text[], $4::text[], $5::text[], $6::boolean[])`, t.env, pv.ID, added, digests, ids, reused)
			if err := store.RequireRows(result, err, len(added)); err != nil {
				return err
			}
			event := actor.event(t.env, "script.register.from_version", pv.ID, map[string]any{
				"product": pv.Product, "version": pv.Version, "registeredCount": registered,
				"reusedCount": len(added) - registered, "totalScripts": len(pv.Scripts), "comment": comment,
			})
			if err := audit.RecordEnv(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetVersionScriptsForEnv reads the authorized version, links and registry
// from one snapshot. A version link cannot substitute for a live match.
func (s *Service) GetVersionScriptsForEnv(ctx context.Context, envID, versionID string) (VersionScriptsView, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return VersionScriptsView{}, err
	}
	defer tx.Rollback()
	if !validVersionID(versionID) {
		return VersionScriptsView{}, sql.ErrNoRows
	}
	var pv ProductVersion
	// Registration needs the complete scripts for content and parameter checks,
	// but never expands service templates, file metadata or artifact lists.
	if err := tx.QueryRowContext(ctx, `SELECT id,product,version,upgrade_from
 FROM delivery_product_versions WHERE id=$1 AND `+readyVersion, versionID).Scan(&pv.ID, &pv.Product, &pv.Version, pq.Array(&pv.UpgradeFrom)); err != nil {
		return VersionScriptsView{}, err
	}
	batch := singleVersion(versionID, &pv)
	if err := batch.scripts(ctx, tx); err != nil {
		return VersionScriptsView{}, err
	}
	if len(pv.Scripts) > 0 {
		if err := batch.parameters(ctx, tx); err != nil {
			return VersionScriptsView{}, err
		}
	}
	return registrationTarget{env: envID}.view(ctx, tx, pv)
}

func (t registrationTarget) view(ctx context.Context, tx *sql.Tx, pv ProductVersion) (VersionScriptsView, error) {
	links, scripts, err := t.snapshot(ctx, tx, []ProductVersion{pv}, false)
	if err != nil {
		return VersionScriptsView{}, err
	}
	view := VersionScriptsView{VersionID: pv.ID, Product: pv.Product, Version: pv.Version, Items: make([]VersionScriptStatus, 0, len(pv.Scripts))}
	// 只取相对已就绪来源版本有变化的脚本名。来源没有同名脚本也属于变化。
	changed := make(map[string]bool)
	if len(pv.Scripts) > 0 && len(pv.UpgradeFrom) > 0 {
		err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			changed[name] = true
			return nil
		}, `SELECT c.script_name
 FROM delivery_product_versions v JOIN delivery_version_scripts c ON c.version_id=$3
 LEFT JOIN delivery_version_scripts p ON p.version_id=v.id AND p.script_name=c.script_name
 WHERE v.product=$1 AND v.version=$2 AND v.`+readyVersion+` AND p.sha256 IS DISTINCT FROM c.sha256`, pv.Product, pv.UpgradeFrom[0], pv.ID)
		if err != nil {
			return VersionScriptsView{}, err
		}
	}

	for _, sc := range pv.Scripts {
		item := VersionScriptStatus{
			ScriptName:      sc.Name,
			Service:         sc.Service,
			Type:            sc.Type,
			SHA256:          sc.SHA256,
			Status:          "unregistered",
			ChangedFromPrev: changed[sc.Name],
		}

		row := scripts[strings.ToLower(sc.SHA256)]
		link, linked := links[scriptKey{pv.ID, sc.Name}]
		if row.matches(sc, ComputeScriptParamRules(sc, pv.Parameters)) && (!linked || link.matches(sc, row)) {
			item.Status = ops.ScriptStatusApproved
			item.OpsScriptID = row.id
			item.OpsScriptName = row.name
			item.ExecuteUser = row.user
			item.ExecuteUserSource = "registered"
			if row.user == "" {
				item.ExecuteUserSource = "agent_process"
			}
			item.ReusedExisting = !linked || link.reused
			view.ApprovedCount++
			if item.ReusedExisting {
				view.ReusedCount++
			}
		} else {
			view.PendingCount++
		}
		view.Items = append(view.Items, item)
	}
	view.AllApproved = view.PendingCount == 0
	return view, nil
}
