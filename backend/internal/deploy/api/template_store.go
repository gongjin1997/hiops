package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

// templateSource joins each template with one of its versions; templateColumns
// lists what scanTemplate reads from it.
const (
	templateSource  = ` FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id `
	currentVersion  = templateSource + ` AND v.live AND v.version=t.current_version `
	templateColumns = `t.id,v.revision,v.version,v.name,v.description,v.source_version_id,v.parameters,v.steps,v.created_by,v.updated_at`
)

type rowScanner interface{ Scan(...any) error }

func scanTemplate(row rowScanner, more ...any) (TemplateRecord, error) {
	var t TemplateRecord
	var params, steps []byte
	var updated time.Time
	err := row.Scan(append([]any{&t.ID, &t.Revision, &t.Version, &t.Name, &t.Description, &t.SourceVersionID, &params, &steps, &t.CreatedBy, &updated}, more...)...)
	if err != nil {
		return TemplateRecord{}, err
	}
	t.UpdatedAt = wireTime(updated)
	if err := t.decodeContent(params, steps); err != nil {
		return TemplateRecord{}, err
	}
	return t, nil
}

func (t *TemplateRecord) decodeContent(params, steps []byte) error {
	t.ReadOnly = t.SourceVersionID != ""
	if err := json.Unmarshal(params, &t.Parameters); err != nil {
		return fmt.Errorf("读取部署模板 %s 的参数: %w", t.ID, err)
	}
	var err error
	if t.Steps, err = decodeSteps(steps); err != nil {
		return fmt.Errorf("读取部署模板 %s 的步骤: %w", t.ID, err)
	}
	return nil
}

// Keep one row per input, including repeated versions and missing members.
// Only execution needs the full documents. Saving and admission use identities.
func readMemberTemplates(ctx context.Context, q reader, members []RunGroupMember, content bool) ([]TemplateRecord, error) {
	ids, versions := make(pq.StringArray, len(members)), make(pq.StringArray, len(members))
	for i, m := range members {
		ids[i], versions[i] = m.TemplateID, m.TemplateVersion
	}
	rows, err := q.QueryContext(ctx, `SELECT coalesce(t.id,''),coalesce(v.version,''),coalesce(v.revision,''),
 coalesce(v.name,''),coalesce(v.source_version_id,''),CASE WHEN $3 THEN v.parameters END,CASE WHEN $3 THEN v.steps END
 FROM unnest($1::text[],$2::text[]) WITH ORDINALITY m(id,version,pos)
 LEFT JOIN deploy_templates t ON t.id=m.id
 LEFT JOIN deploy_template_versions v ON v.template_id=t.id AND v.live AND v.version=coalesce(nullif(m.version,''),t.current_version)
 ORDER BY m.pos`, ids, versions, content)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TemplateRecord, 0, len(members))
	for rows.Next() {
		var t TemplateRecord
		var params, steps []byte
		if err := rows.Scan(&t.ID, &t.Version, &t.Revision, &t.Name, &t.SourceVersionID, &params, &steps); err != nil {
			return nil, err
		}
		if content && t.Version != "" {
			if err := t.decodeContent(params, steps); err != nil {
				return nil, err
			}
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(members) {
		return nil, fmt.Errorf("读取运行组模板数量不符，期望 %d，读取 %d", len(members), len(out))
	}
	return out, nil
}

func wireTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// readTemplate reads one version. An empty version is the current one. With a
// revision it returns exactly that content, even after it was replaced or the
// version was deleted, so a stack can still show what it was created from.
func readTemplate(ctx context.Context, q reader, id, version, revision string) (TemplateRecord, error) {
	return scanTemplate(q.QueryRowContext(ctx, `SELECT `+templateColumns+templateSource+`
 WHERE t.id=$1 AND v.version=CASE WHEN $2='' THEN t.current_version ELSE $2 END
 AND CASE WHEN $3='' THEN v.live ELSE v.revision=$3 END`, id, version, revision))
}

// templateRevision digests everything a deployment depends on, including the
// identity of the version, so a copy never shares a revision with its source.
func templateRevision(t TemplateRecord, params, steps []byte) string {
	b, _ := json.Marshal([]any{t.ID, t.Version, t.Name, t.Description, t.SourceVersionID, json.RawMessage(params), json.RawMessage(steps)})
	return store.TokenDigest(string(b))
}

// SaveTemplate writes one version and makes it the current one. Content that
// it replaces stays readable by revision. The caller holds the write lock.
func SaveTemplate(ctx context.Context, tx *sql.Tx, actor string, t TemplateRecord) (TemplateRecord, error) {
	fillStepKeys(t.Steps)
	if t.Parameters == nil {
		t.Parameters = []contract.TemplateParam{}
	}
	params, err := json.Marshal(t.Parameters)
	if err != nil {
		return t, err
	}
	steps, err := encodeSteps(t.Steps)
	if err != nil {
		return t, err
	}
	now := time.Now().UTC()
	createdBy, createdAt := actor, now
	err = tx.QueryRowContext(ctx, `UPDATE deploy_template_versions SET live=false WHERE template_id=$1 AND version=$2 AND live RETURNING created_by,created_at`, t.ID, t.Version).Scan(&createdBy, &createdAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return t, err
	}
	write := exactWriter{tx}
	if _, err := write.ExecContext(ctx, `INSERT INTO deploy_templates(id,current_version) VALUES($1,$2)
 ON CONFLICT (id) DO UPDATE SET current_version=excluded.current_version`, t.ID, t.Version); err != nil {
		return t, err
	}
	// The same content saved again brings its earlier row back.
	revision := templateRevision(t, params, steps)
	if _, err := write.ExecContext(ctx, `INSERT INTO deploy_template_versions
 (template_id,revision,version,name,description,source_version_id,parameters,steps,created_by,created_at,updated_by,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
 ON CONFLICT (template_id,revision) DO UPDATE SET live=true,created_by=excluded.created_by,created_at=excluded.created_at,
  updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		t.ID, revision, t.Version, t.Name, t.Description, t.SourceVersionID, string(params), string(steps), createdBy, createdAt, actor, now); err != nil {
		return t, err
	}
	return readTemplate(ctx, tx, t.ID, t.Version, revision)
}

type RunGroupReference struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// groupReferences lists, for each version of a template, the run group
// versions that use it. Every saved run group version can still be started.
func groupReferences(ctx context.Context, q reader, id, version string) (map[string][]RunGroupReference, error) {
	rows, err := q.QueryContext(ctx, `SELECT m->>'templateVersion',g.id,g.name,gv.version
 FROM deploy_run_groups g JOIN deploy_run_group_versions gv ON gv.group_id=g.id CROSS JOIN LATERAL jsonb_array_elements(gv.members) m
 WHERE g.deleted_at IS NULL AND m->>'templateId'=$1 AND ($2='' OR m->>'templateVersion'=$2)
 GROUP BY 1,g.id,gv.version,gv.seq ORDER BY g.seq,gv.seq`, id, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[string][]RunGroupReference{}
	for rows.Next() {
		var version string
		var g RunGroupReference
		if err := rows.Scan(&version, &g.ID, &g.Name, &g.Version); err != nil {
			return nil, err
		}
		refs[version] = append(refs[version], g)
	}
	return refs, rows.Err()
}

// StackOpsMemberSteps reads the revision a stack was created from. Only a
// full, unique host parameter used by a registered script identifies a member
// group. It returns that parameter and the script and digest of each step.
func StackOpsMemberSteps(ctx context.Context, tx *sql.Tx, id, version, revision string) (string, map[string]string, error) {
	t, ok, err := stackOpsTemplate(ctx, tx, id, version, revision)
	if err != nil || !ok {
		return "", nil, err
	}
	host := ""
	for _, p := range t.Parameters {
		if p.Type != contract.ParamTypeHost {
			continue
		}
		if host != "" || p.Sensitive {
			return "", nil, nil
		}
		host = p.Key
	}
	if host == "" {
		return "", nil, nil
	}
	steps := map[string]string{}
	for _, st := range t.Steps {
		if st.Disable || st.Type != "script" {
			continue
		}
		if ref, _, ok := contract.FormatHostParamValue(st.Config["hosts"]); !ok || ref != "${"+host+"}" {
			continue
		}
		script, _ := st.Config["scriptId"].(string)
		digest, _ := st.Config["scriptDigest"].(string)
		if script == "" {
			continue
		}
		if digest == "" {
			return "", nil, nil
		}
		steps[st.Key] = strings.ToLower(digest)
	}
	return host, steps, nil
}

// stackOpsTemplate reads a pinned environment template. Product templates
// carry their own scripts and have no stack operations.
func stackOpsTemplate(ctx context.Context, tx *sql.Tx, id, version, revision string) (TemplateRecord, bool, error) {
	if version == "" || revision == "" {
		return TemplateRecord{}, false, nil
	}
	t, err := readTemplate(ctx, tx, id, version, revision)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil && !t.ReadOnly, err
}

// StackOpsSharedParams returns the values a stack was started with for the
// parameters that are neither sensitive nor hosts.
func StackOpsSharedParams(ctx context.Context, tx *sql.Tx, stackID, id, version, revision string) (map[string]string, error) {
	t, ok, err := stackOpsTemplate(ctx, tx, id, version, revision)
	if err != nil || !ok {
		return nil, err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT parameters FROM deploy_stacks WHERE id=$1`, stackID).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return nil, err
	}
	var stored map[string]string
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("读取部署堆栈 %s 的参数: %w", strconv.Quote(stackID), err)
	}
	out := map[string]string{}
	for _, p := range t.Parameters {
		if v, ok := stored[p.Key]; ok && p.StackShared() {
			out[p.Key] = v
		}
	}
	return out, nil
}
