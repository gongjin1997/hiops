package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type scriptLink struct {
	id, digest, status, source string
	reused                     bool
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

// Dispatch selects the most recent approved row by app and digest. The
// signed registry deduplicates by digest, type AND account. Check both:
// two identities cannot safely be resolved by picking the newest one.
func (t registrationTarget) snapshot(ctx context.Context, tx *sql.Tx, pv ProductVersion, write bool) (map[string]scriptLink, map[string]registryScript, error) {
	links := make(map[string]scriptLink)
	scripts := make(map[string]registryScript)
	if len(pv.Scripts) == 0 {
		return links, scripts, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT script_name,ops_script_id,lower(sha256),status,approval_source,reused_existing
 FROM delivery_version_script_approvals WHERE environment_id=$1 AND version_id=$2`, t.env, pv.ID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var link scriptLink
		if err := rows.Scan(&name, &link.id, &link.digest, &link.status, &link.source, &link.reused); err != nil {
			return nil, nil, err
		}
		links[name] = link
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	digests := make([]string, 0, len(pv.Scripts))
	for _, sc := range pv.Scripts {
		digests = append(digests, strings.ToLower(sc.SHA256))
	}
	err = store.WithEnvironmentTables(ctx, tx, t.namespace, func() error {
		query := `SELECT id,coalesce(script_name,''),lower(sha256),coalesce(type,'shell'),coalesce(execute_user,''),
  coalesce(script_status,''),coalesce(content,''),param_rules FROM ops_scripts
  WHERE appid=$1 AND lower(sha256)=ANY($2)
  ORDER BY registry_revision DESC,created_date DESC,id DESC`
		if write {
			query += " FOR SHARE"
		}
		rows, err := tx.QueryContext(ctx, query, t.app, pq.Array(digests))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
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
				continue
			}
			scripts[digest] = row
		}
		return rows.Err()
	})
	return links, scripts, err
}

func (r registryScript) matches(sc ScriptEntry, rules map[string]string) bool {
	return !r.invalid && r.id != "" && r.kind == scriptKind(sc.Type) &&
		strings.EqualFold(agentproto.ScriptContentDigest(sc.Content), sc.SHA256) && maps.Equal(r.rules, rules)
}

func (l scriptLink) matches(sc ScriptEntry, r registryScript) bool {
	return l.status == ops.ScriptStatusApproved && l.id == r.id && strings.EqualFold(l.digest, sc.SHA256)
}

var invalidNameChar = regexp.MustCompile(`[^一-龥a-zA-Z0-9_.-]`)

// The display prefix is bounded in characters, not bytes. The suffix binds
// the complete original name, version and digest. A collision fails closed.
func registryName(pv ProductVersion, sc ScriptEntry) string {
	prefix := []rune(invalidNameChar.ReplaceAllString(sc.Name, "_"))
	key := strings.Join([]string{pv.Product, pv.Version, sc.Name, strings.ToLower(sc.SHA256)}, "\x00")
	return string(prefix[:min(len(prefix), 15)]) + "-" + store.TokenDigest(key)[:16]
}

func (t registrationTarget) create(ctx context.Context, tx *sql.Tx, pv ProductVersion, sc ScriptEntry, rules map[string]string, user, actor string) (registryScript, error) {
	name := registryName(pv, sc)
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND script_name=$2)`, t.app, name).Scan(&exists); err != nil {
		return registryScript{}, err
	}
	if exists {
		return registryScript{}, errRegistrationConflict
	}
	rec, err := ops.CreateScriptTx(ctx, tx, t.app, actor, ops.OpsScriptMutationRequest{
		Name: name, Description: "产品版本脚本 " + pv.Product + "@" + pv.Version + " (" + sc.Service + ")",
		Type: scriptKind(sc.Type), Content: sc.Content, ParamRules: rules, ExecuteUser: user,
	})
	if err != nil {
		var invalid *httpx.ReleaseError
		if errors.As(err, &invalid) {
			return registryScript{}, errInvalidScript
		}
		return registryScript{}, err
	}
	row := registryScript{id: rec.ID, name: rec.Name, kind: rec.Type, user: rec.ExecuteUser, rules: rec.ParamRules}
	if rec.Status != ops.ScriptStatusApproved || rec.DigestMismatch || rec.ExecuteUser != user || rec.Name != name || !row.matches(sc, rules) {
		return registryScript{}, errRegistrationConflict
	}
	return row, nil
}

func (t registrationTarget) register(ctx context.Context, tx *sql.Tx, pv ProductVersion, actor registrationActor, importing bool) error {
	if err := t.lock(ctx, tx, actor, importing); err != nil {
		return err
	}
	return t.registerLocked(ctx, tx, pv, actor, nil)
}

func (t registrationTarget) registerLocked(ctx context.Context, tx *sql.Tx, pv ProductVersion, actor registrationActor, identities map[string]string) error {
	links, scripts, err := t.snapshot(ctx, tx, pv, true)
	if err != nil {
		return err
	}
	var added []string
	registered := 0
	err = store.WithEnvironmentTables(ctx, tx, t.namespace, func() error {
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
			if link, ok := links[sc.Name]; ok {
				// A stale approval must never silently recreate a deleted/revoked row.
				if !reuse || !link.matches(sc, row) {
					return errRegistrationConflict
				}
				seen[digest] = true
				continue
			}
			source := "reused_sha256"
			if !reuse {
				// A new version can add a B01 parameter revision under the same
				// identity. Two rules for one digest in this batch are ambiguous.
				if seen[digest] {
					return errRegistrationConflict
				}
				// Older app rows can predate the revision counter. The native
				// creator must advance past the highest legacy revision.
				if registered == 0 {
					if _, err := tx.ExecContext(ctx, `INSERT INTO ops_script_registry_meta(app_id, revision, updated_at)
 SELECT $1,coalesce(max(registry_revision),1),now() FROM ops_scripts WHERE appid=$1
 ON CONFLICT (app_id) DO UPDATE SET revision=EXCLUDED.revision,updated_at=now()
 WHERE ops_script_registry_meta.revision < EXCLUDED.revision`, t.app); err != nil {
						return err
					}
				}
				created, err := t.create(ctx, tx, pv, sc, rules, user, actor.id)
				if err != nil {
					return err
				}
				row = created
				scripts[digest] = row
				registered++
				source = "version_register:" + pv.Product + "@" + pv.Version
			}
			seen[digest] = true
			links[sc.Name] = scriptLink{id: row.id, digest: digest, source: source, reused: reuse}
			added = append(added, sc.Name)
		}
		return nil
	})
	if err != nil || len(added) == 0 {
		return err
	}
	comment := strings.TrimSpace(t.request.Comment)
	if comment == "" {
		comment = "产品版本自动登记 " + pv.Product + "@" + pv.Version
	}
	for _, name := range added {
		link := links[name]
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_script_approvals
  (environment_id,version_id,script_name,sha256,status,reused_existing,ops_script_id,approval_source,decided_by,comment,updated_at)
  VALUES($1,$2,$3,$4,'approved',$5,$6,$7,$8,$9,now())`, t.env, pv.ID, name, link.digest, link.reused, link.id, link.source, actor.id, comment); err != nil {
			return err
		}
	}
	return recordEnvAudit(ctx, tx, t.env, actor.id, actor.name, actor.kind, "script.register.from_version", pv.ID, map[string]any{
		"product": pv.Product, "version": pv.Version, "registeredCount": registered,
		"reusedCount": len(added) - registered, "totalScripts": len(pv.Scripts), "comment": comment,
	})
}

const scriptPreviewChars = 300

// Stop on a character boundary, without copying the rest of a large script.
func scriptPreview(s string) string {
	if len(s) <= scriptPreviewChars {
		return s
	}
	n := 0
	for i := range s {
		if n == scriptPreviewChars {
			return s[:i] + "..."
		}
		n++
	}
	return s
}

// GetVersionScriptsForEnv reads the authorized version, links and registry
// from one snapshot. No historical approval can substitute for a live match.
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
	var upgradeFrom []byte
	// Registration needs the complete scripts for content and parameter checks,
	// but never expands service templates, file metadata or artifact lists.
	if err := tx.QueryRowContext(ctx, `SELECT id,product,version,upgrade_from
 FROM delivery_product_versions WHERE id=$1 AND `+readyVersion, versionID).Scan(&pv.ID, &pv.Product, &pv.Version, &upgradeFrom); err != nil {
		return VersionScriptsView{}, err
	}
	pv.Scripts, err = loadVersionScripts(ctx, tx, versionID)
	if err != nil {
		return VersionScriptsView{}, err
	}
	target := registrationTarget{env: envID}
	if len(pv.Scripts) > 0 {
		if err := json.Unmarshal(upgradeFrom, &pv.UpgradeFrom); err != nil {
			return VersionScriptsView{}, err
		}
		pv.Parameters, err = loadParamDefinitions(ctx, tx, versionID)
		if err != nil {
			return VersionScriptsView{}, err
		}
		target, err = s.registry(ctx, envID)
		if err != nil {
			return VersionScriptsView{}, err
		}
		if err := target.checkNamespace(ctx, tx, false); err != nil {
			return VersionScriptsView{}, err
		}
	}
	return target.view(ctx, tx, pv)
}

func (t registrationTarget) view(ctx context.Context, tx *sql.Tx, pv ProductVersion) (VersionScriptsView, error) {
	links, scripts, err := t.snapshot(ctx, tx, pv, false)
	if err != nil {
		return VersionScriptsView{}, err
	}
	view := VersionScriptsView{VersionID: pv.ID, Product: pv.Product, Version: pv.Version, Items: make([]VersionScriptStatus, 0, len(pv.Scripts))}
	// Load previous version's script digests (if UpgradeFrom exists) to highlight diffs.
	prevSHA := map[string]string{}
	prevContent := map[string]string{}
	if len(pv.Scripts) > 0 && len(pv.UpgradeFrom) > 0 {
		// Only ready shared versions can supply a previous preview. Read
		// one extra character so the preview can distinguish an exact length.
		rows, err := tx.QueryContext(ctx, `SELECT script_name,sha256,left(content,$3) FROM delivery_version_scripts
 WHERE version_id=(SELECT id FROM delivery_product_versions WHERE product=$1 AND version=$2 AND `+readyVersion+`)`, pv.Product, pv.UpgradeFrom[0], scriptPreviewChars+1)
		if err != nil {
			return VersionScriptsView{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var name, digest, content string
			if err := rows.Scan(&name, &digest, &content); err != nil {
				return VersionScriptsView{}, err
			}
			prevSHA[name] = digest
			prevContent[name] = content
		}
		if err := rows.Err(); err != nil {
			return VersionScriptsView{}, err
		}
	}

	for _, sc := range pv.Scripts {
		item := VersionScriptStatus{
			ScriptName:     sc.Name,
			Service:        sc.Service,
			Type:           sc.Type,
			SHA256:         sc.SHA256,
			Status:         "unregistered",
			ContentPreview: scriptPreview(sc.Content),
		}
		if ps, ok := prevSHA[sc.Name]; ok {
			item.PreviousSHA256 = ps
			item.ChangedFromPrev = ps != sc.SHA256
			item.PrevContentSample = scriptPreview(prevContent[sc.Name])
		} else if len(prevSHA) > 0 {
			item.ChangedFromPrev = true
		}

		row := scripts[strings.ToLower(sc.SHA256)]
		link, linked := links[sc.Name]
		if row.matches(sc, ComputeScriptParamRules(sc, pv.Parameters)) && (!linked || link.matches(sc, row)) {
			item.Status = ops.ScriptStatusApproved
			item.OpsScriptID = row.id
			item.OpsScriptName = row.name
			item.ExecuteUser = row.user
			item.ExecuteUserSource = "registered"
			if row.user == "" {
				item.ExecuteUserSource = "agent_process"
			}
			item.ApprovalSource = "reused_sha256"
			item.ReusedExisting = true
			if linked {
				item.ApprovalSource = link.source
				item.ReusedExisting = link.reused
			}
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
