package artifact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/openapi"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	hiopsstore "hiops/internal/store"
)

// UnifiedArtifactRulesSchema creates the single shared artifact ruleset and rule tables
// (delivery_artifact_rulesets and delivery_artifact_rules, 方案 6.6 / 迁移对照 4.1 / ISS-09),
// merges existing delivery ("model") and ops ("foundation") rulesets with delivery winning
// on name/id conflict (方案 10.1), repoints ops_project_category_t to delivery_artifact_rulesets,
// and drops the legacy dual-family path rule tables.
var UnifiedArtifactRulesSchema = `
CREATE TABLE IF NOT EXISTS delivery_artifact_rulesets (
 id text PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL DEFAULT '',
 creator text NOT NULL DEFAULT '',
 updater text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS delivery_artifact_rules (
 id text PRIMARY KEY,
 ruleset_id text NOT NULL REFERENCES delivery_artifact_rulesets(id) ON DELETE CASCADE,
 name text NOT NULL,
 name_cn text NOT NULL DEFAULT '',
 storage_rule text NOT NULL DEFAULT '',
 registry_rule text NOT NULL DEFAULT '',
 variables jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(variables) = 'array'),
 creator text NOT NULL DEFAULT '',
 updater text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (ruleset_id, name)
);
CREATE INDEX IF NOT EXISTS delivery_artifact_rules_time_idx
 ON delivery_artifact_rules(ruleset_id, updated_at, id);

DO $$
DECLARE
 c record;
BEGIN
 IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL THEN
  -- 1. Delivery ("model") rulesets win on id or name conflict (方案 10.1).
  INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater, created_at, updated_at)
  SELECT id, name, coalesce(description, ''), creator, updater, created_at, updated_at
  FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset
  WHERE family = 'model'
  ORDER BY created_at, id
  ON CONFLICT DO NOTHING;

  -- 2. Non-delivery ("foundation") rulesets fill remaining unique entries.
  INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater, created_at, updated_at)
  SELECT id, name, coalesce(description, ''), creator, updater, created_at, updated_at
  FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset
  WHERE family <> 'model'
  ORDER BY created_at, id
  ON CONFLICT DO NOTHING;

  IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_rule') IS NOT NULL THEN
   -- 3. Delivery ("model") rules first.
   INSERT INTO delivery_artifact_rules(
    id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables,
    creator, updater, created_at, updated_at
   )
   SELECT r.id, target_rs.id, r.name, coalesce(r.name_cn, ''), coalesce(r.` + hiopsstore.BootstrapStoreRule + `, ''),
          coalesce(r.` + hiopsstore.BootstrapRegistryRule + `, ''), r.variables,
          r.creator, r.updater, r.created_at, r.updated_at
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_rule r
   JOIN ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
     ON old_rs.family = r.family AND old_rs.id = r.ruleset_id
   JOIN delivery_artifact_rulesets target_rs
     ON target_rs.id = old_rs.id OR target_rs.name = old_rs.name
   WHERE r.family = 'model'
   ORDER BY r.created_at, r.id
   ON CONFLICT DO NOTHING;

   -- 4. Non-delivery ("foundation") rules second (delivery wins on (ruleset_id, name) or id conflict).
   INSERT INTO delivery_artifact_rules(
    id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables,
    creator, updater, created_at, updated_at
   )
   SELECT r.id, target_rs.id, r.name, coalesce(r.name_cn, ''), coalesce(r.` + hiopsstore.BootstrapStoreRule + `, ''),
          coalesce(r.` + hiopsstore.BootstrapRegistryRule + `, ''), r.variables,
          r.creator, r.updater, r.created_at, r.updated_at
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_rule r
   JOIN ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
     ON old_rs.family = r.family AND old_rs.id = r.ruleset_id
   JOIN delivery_artifact_rulesets target_rs
     ON target_rs.id = old_rs.id OR target_rs.name = old_rs.name
   WHERE r.family <> 'model'
   ORDER BY r.created_at, r.id
   ON CONFLICT DO NOTHING;
  END IF;
 END IF;

 -- 5. Repoint ops_project_category_t from dual-family path_ruleset to delivery_artifact_rulesets.
 IF to_regclass('ops_project_category_t') IS NOT NULL THEN
  FOR c IN
   SELECT conname FROM pg_constraint
   WHERE conrelid = 'ops_project_category_t'::regclass
     AND contype = 'f'
     AND (
       (to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL
        AND confrelid = to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset'))
       OR confrelid = to_regclass('delivery_artifact_rulesets')
     )
  LOOP
   EXECUTE format('ALTER TABLE ops_project_category_t DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;

  IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL THEN
   UPDATE ops_project_category_t cat
   SET rulesetid = target_rs.id
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
   JOIN delivery_artifact_rulesets target_rs ON target_rs.name = old_rs.name
   WHERE cat.rulesetid = old_rs.id
     AND NOT EXISTS (SELECT 1 FROM delivery_artifact_rulesets cur WHERE cur.id = cat.rulesetid);
  END IF;

  ALTER TABLE ops_project_category_t DROP COLUMN IF EXISTS ruleset_family;
  ALTER TABLE ops_project_category_t
   ADD CONSTRAINT ops_project_category_ruleset_fk
   FOREIGN KEY (rulesetid) REFERENCES delivery_artifact_rulesets(id);
 END IF;

 DROP TABLE IF EXISTS ` + hiopsstore.BootstrapTablePrefix + `path_rule;
 DROP TABLE IF EXISTS ` + hiopsstore.BootstrapTablePrefix + `path_ruleset;
END $$;
`

// ArtifactRuleConflict records a naming or ID collision where the delivery ruleset/rule
// was retained over an ops/foundation duplicate during migration (方案 10.1).
type ArtifactRuleConflict struct {
	Kind           string `json:"kind"` // "ruleset" or "rule"
	Name           string `json:"name"`
	RetainedID     string `json:"retainedId"`
	SkippedID      string `json:"skippedId"`
	SkippedFamily  string `json:"skippedFamily"`
	TargetRuleset  string `json:"targetRuleset,omitempty"`
	ResolutionNote string `json:"resolutionNote"`
}

// ArtifactRuleMigrationReport summarizes idempotent legacy artifact rule consolidation.
type ArtifactRuleMigrationReport struct {
	RulesetsMigrated int64                  `json:"rulesetsMigrated"`
	RulesMigrated    int64                  `json:"rulesMigrated"`
	Conflicts        []ArtifactRuleConflict `json:"conflicts"`
}

// MigrateLegacyArtifactRulesTx idempotently merges any legacy dual-family path_ruleset / path_rule
// rows into delivery_artifact_rulesets and delivery_artifact_rules, keeping delivery ("model")
// entries on conflict and returning every skipped conflict for the upgrade report (方案 10.1).
func MigrateLegacyArtifactRulesTx(ctx context.Context, tx *sql.Tx) (ArtifactRuleMigrationReport, error) {
	report := ArtifactRuleMigrationReport{Conflicts: []ArtifactRuleConflict{}}
	var hasLegacySets, hasLegacyRules bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('`+hiopsstore.BootstrapTablePrefix+`path_ruleset') IS NOT NULL,
 to_regclass('`+hiopsstore.BootstrapTablePrefix+`path_rule') IS NOT NULL`).Scan(&hasLegacySets, &hasLegacyRules); err != nil {
		return report, err
	}
	if !hasLegacySets {
		return report, nil
	}

	type legacySet struct {
		family, id, name, desc, creator, updater string
		createdAt, updatedAt                     time.Time
	}
	rows, err := tx.QueryContext(ctx, `SELECT family, id, name, coalesce(description,''), creator, updater, created_at, updated_at
 FROM `+hiopsstore.BootstrapTablePrefix+`path_ruleset
 ORDER BY CASE WHEN family='model' THEN 0 ELSE 1 END, created_at, id`)
	if err != nil {
		return report, err
	}
	var legacySets []legacySet
	for rows.Next() {
		var s legacySet
		if err := rows.Scan(&s.family, &s.id, &s.name, &s.desc, &s.creator, &s.updater, &s.createdAt, &s.updatedAt); err != nil {
			rows.Close()
			return report, err
		}
		legacySets = append(legacySets, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	rows.Close()

	// Map (family, old_id) -> unified ruleset id.
	setIDMap := map[string]string{}
	for _, s := range legacySets {
		var existingID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_artifact_rulesets WHERE id=$1 OR name=$2 LIMIT 1`, s.id, s.name).Scan(&existingID)
		if err == nil {
			setIDMap[s.family+":"+s.id] = existingID
			if s.family != "model" {
				report.Conflicts = append(report.Conflicts, ArtifactRuleConflict{
					Kind:           "ruleset",
					Name:           s.name,
					RetainedID:     existingID,
					SkippedID:      s.id,
					SkippedFamily:  s.family,
					ResolutionNote: "同名或同编号规则集冲突，保留交付侧规则集",
				})
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return report, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater, created_at, updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, s.id, s.name, s.desc, s.creator, s.updater, s.createdAt, s.updatedAt)
		if err != nil {
			return report, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			report.RulesetsMigrated += n
		}
		setIDMap[s.family+":"+s.id] = s.id
	}

	if hasLegacyRules {
		type legacyRule struct {
			family, id, rulesetID, name, nameCN, storageRule, registryRule string
			variables                                                      []byte
			creator, updater                                               string
			createdAt, updatedAt                                           time.Time
		}
		rRows, err := tx.QueryContext(ctx, `SELECT family, id, ruleset_id, name, coalesce(name_cn,''),
 coalesce(`+hiopsstore.BootstrapStoreRule+`,''), coalesce(`+hiopsstore.BootstrapRegistryRule+`,''),
 variables, creator, updater, created_at, updated_at
 FROM `+hiopsstore.BootstrapTablePrefix+`path_rule
 ORDER BY CASE WHEN family='model' THEN 0 ELSE 1 END, created_at, id`)
		if err != nil {
			return report, err
		}
		var legacyRules []legacyRule
		for rRows.Next() {
			var r legacyRule
			if err := rRows.Scan(&r.family, &r.id, &r.rulesetID, &r.name, &r.nameCN, &r.storageRule, &r.registryRule, &r.variables, &r.creator, &r.updater, &r.createdAt, &r.updatedAt); err != nil {
				rRows.Close()
				return report, err
			}
			legacyRules = append(legacyRules, r)
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return report, err
		}
		rRows.Close()

		for _, r := range legacyRules {
			targetSet := setIDMap[r.family+":"+r.rulesetID]
			if targetSet == "" {
				targetSet = r.rulesetID
			}
			var existingID string
			err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_artifact_rules WHERE id=$1 OR (ruleset_id=$2 AND name=$3) LIMIT 1`, r.id, targetSet, r.name).Scan(&existingID)
			if err == nil {
				if r.family != "model" {
					report.Conflicts = append(report.Conflicts, ArtifactRuleConflict{
						Kind:           "rule",
						Name:           r.name,
						RetainedID:     existingID,
						SkippedID:      r.id,
						SkippedFamily:  r.family,
						TargetRuleset:  targetSet,
						ResolutionNote: "同一规则集下同名或同编号规则冲突，保留交付侧规则",
					})
				}
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return report, err
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO delivery_artifact_rules(
 id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables, creator, updater, created_at, updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`,
				r.id, targetSet, r.name, r.nameCN, r.storageRule, r.registryRule, r.variables, r.creator, r.updater, r.createdAt, r.updatedAt)
			if err != nil {
				return report, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				report.RulesMigrated += n
			}
		}
	}
	return report, nil
}

// ArtifactRulesetRecord represents one unified artifact ruleset in /api/v1.
type ArtifactRulesetRecord struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Creator     string    `json:"createdBy"`
	Updater     string    `json:"updatedBy"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// ArtifactRuleRecord represents one unified artifact path rule in /api/v1.
// ArtifactRuleResponse describes the JSON array stored as raw bytes in
// ArtifactRuleRecord. Its element fields are validated by ruleVariables.
type ArtifactRuleResponse struct {
	ArtifactRuleRecord
	Variables []struct {
		Name  string `json:"varname"`
		Field string `json:"mapfield"`
		Split string `json:"splitrule,omitempty"`
	} `json:"variables"`
}

type ArtifactRuleRecord struct {
	ID           string          `json:"id"`
	RulesetID    string          `json:"rulesetId"`
	Name         string          `json:"name"`
	NameCN       string          `json:"nameCn"`
	StorageRule  string          `json:"storageRule"`
	RegistryRule string          `json:"registryRule"`
	Variables    json.RawMessage `json:"variables"`
	Creator      string          `json:"createdBy"`
	Updater      string          `json:"updatedBy"`
	CreatedAt    time.Time       `json:"createdAt"`
	UpdatedAt    time.Time       `json:"updatedAt"`
}

// ArtifactRulesetInput creates or updates an artifact path ruleset (G01/G05).
type ArtifactRulesetInput struct {
	Name        string `json:"name" label:"规则集名称" required:"true" minLength:"1" maxLength:"64"`
	Description string `json:"description,omitempty" label:"描述" maxLength:"256"`
}

// ArtifactRuleInput creates or updates an artifact path matching rule (G01/G05).
type ArtifactRuleInput struct {
	RulesetID    string `json:"rulesetId" label:"所属规则集" required:"true"`
	Name         string `json:"name" label:"规则编码" required:"true" minLength:"1" maxLength:"64"`
	NameCN       string `json:"nameCn" label:"规则名称" required:"true" minLength:"1" maxLength:"64"`
	StorageRule  string `json:"storageRule" label:"对象存储路径规则" required:"true" maxLength:"512"`
	RegistryRule string `json:"registryRule,omitempty" label:"镜像仓库路径规则" maxLength:"512"`
	Variables    any    `json:"variables,omitempty" label:"规则变量"`
}

// UnifiedArtifactRulesService serves /api/v1/environments/{project}/artifact-rulesets* and artifact-rules*.
type UnifiedArtifactRulesService struct {
	ControlDB   *sql.DB
	EnvDB       func(ctx context.Context, project string) (*sql.DB, func(), error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

func (s UnifiedArtifactRulesService) openEnv(w http.ResponseWriter, r *http.Request, project string) (*sql.DB, func(), bool) {
	if s.EnvDB == nil {
		return s.ControlDB, func() {}, true
	}
	db, cleanup, err := s.EnvDB(r.Context(), project)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或不可访问")
		return nil, nil, false
	}
	return db, cleanup, true
}

func (s UnifiedArtifactRulesService) ListRulesets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	where := "WHERE 1=1"
	var args []any
	if name != "" {
		args = append(args, name)
		where += fmt.Sprintf(" AND name=$%d", len(args))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (name ILIKE $%d OR description ILIKE $%d)", len(args), len(args))
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, name, description, creator, updater, created_at, updated_at
 FROM delivery_artifact_rulesets `+where+` ORDER BY updated_at DESC, id`, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]ArtifactRulesetRecord, 0)
	for rows.Next() {
		var it ArtifactRulesetRecord
		if err := rows.Scan(&it.ID, &it.Name, &it.Description, &it.Creator, &it.Updater, &it.CreatedAt, &it.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s UnifiedArtifactRulesService) CreateRuleset(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in ArtifactRulesetInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	var fe httpx.FieldErrors
	if !ruleChinese.MatchString(in.Name) {
		fe.Add("name", "规则集名称不能为空且须符合命名规则")
	}
	if utf8.RuneCountInString(in.Description) > 256 {
		fe.Add("description", "描述长度不能超过 256 个字符")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	id := hiopsstore.UID()
	var item ArtifactRulesetRecord
	err := db.QueryRowContext(r.Context(), `INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater)
 VALUES($1,$2,$3,$4,$4)
 RETURNING id, name, description, creator, updater, created_at, updated_at`,
		id, in.Name, in.Description, actor.ID).
		Scan(&item.ID, &item.Name, &item.Description, &item.Creator, &item.Updater, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			httpx.Fail(w, http.StatusConflict, "规则集名称已存在")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-ruleset.create", ResourceType: "delivery.artifact_ruleset", ResourceID: item.ID, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s UnifiedArtifactRulesService) UpdateRuleset(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var in ArtifactRulesetInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	var fe httpx.FieldErrors
	if !ruleChinese.MatchString(in.Name) {
		fe.Add("name", "规则集名称不能为空且须符合命名规则")
	}
	if utf8.RuneCountInString(in.Description) > 256 {
		fe.Add("description", "描述长度不能超过 256 个字符")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	var item ArtifactRulesetRecord
	err := db.QueryRowContext(r.Context(), `UPDATE delivery_artifact_rulesets
 SET name=$2, description=$3, updater=$4, updated_at=now()
 WHERE id=$1
 RETURNING id, name, description, creator, updater, created_at, updated_at`,
		id, in.Name, in.Description, actor.ID).
		Scan(&item.ID, &item.Name, &item.Description, &item.Creator, &item.Updater, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "规则集不存在")
		return
	}
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			httpx.Fail(w, http.StatusConflict, "规则集名称已存在")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-ruleset.update", ResourceType: "delivery.artifact_ruleset", ResourceID: item.ID, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s UnifiedArtifactRulesService) DeleteRuleset(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	res, err := db.ExecContext(r.Context(), `DELETE FROM delivery_artifact_rulesets WHERE id=$1`, id)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23503" {
			httpx.Fail(w, http.StatusConflict, "规则集仍被制品分类引用，无法删除")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "规则集不存在")
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-ruleset.delete", ResourceType: "delivery.artifact_ruleset", ResourceID: id, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s UnifiedArtifactRulesService) ListRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	rulesetID := strings.TrimSpace(r.URL.Query().Get("rulesetId"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	where := "WHERE 1=1"
	var args []any
	if rulesetID != "" {
		args = append(args, rulesetID)
		where += fmt.Sprintf(" AND ruleset_id=$%d", len(args))
	}
	if name != "" {
		args = append(args, name)
		where += fmt.Sprintf(" AND name=$%d", len(args))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (name ILIKE $%d OR name_cn ILIKE $%d OR storage_rule ILIKE $%d)", len(args), len(args), len(args))
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables, creator, updater, created_at, updated_at
 FROM delivery_artifact_rules `+where+` ORDER BY updated_at DESC, id`, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]ArtifactRuleRecord, 0)
	for rows.Next() {
		var it ArtifactRuleRecord
		if err := rows.Scan(&it.ID, &it.RulesetID, &it.Name, &it.NameCN, &it.StorageRule, &it.RegistryRule, &it.Variables, &it.Creator, &it.Updater, &it.CreatedAt, &it.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s UnifiedArtifactRulesService) CreateRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in ArtifactRuleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.RulesetID = strings.TrimSpace(in.RulesetID)
	in.Name = strings.TrimSpace(in.Name)
	in.NameCN = strings.TrimSpace(in.NameCN)
	in.StorageRule = strings.TrimSpace(in.StorageRule)
	in.RegistryRule = strings.TrimSpace(in.RegistryRule)
	var fe httpx.FieldErrors
	if in.RulesetID == "" {
		fe.Add("rulesetId", "请选择所属规则集")
	}
	if !ruleEnglish.MatchString(in.Name) {
		fe.Add("name", "规则编码不能为空且须由英文、数字、下划线或短横线组成")
	}
	if !ruleChinese.MatchString(in.NameCN) {
		fe.Add("nameCn", "规则中文名称不能为空且须符合命名规则")
	}
	if !rulePattern.MatchString(in.StorageRule) {
		fe.Add("storageRule", "对象存储规则格式错误")
	}
	if in.RegistryRule != "" && !rulePattern.MatchString(in.RegistryRule) {
		fe.Add("registryRule", "镜像仓库规则格式错误")
	}
	varsJSON, err := ruleVariables(in.Variables)
	if err != nil {
		fe.Add("variables", err.Error())
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	id := hiopsstore.UID()
	var item ArtifactRuleRecord
	err = db.QueryRowContext(r.Context(), `INSERT INTO delivery_artifact_rules(
 id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables, creator, updater)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$8)
 RETURNING id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables, creator, updater, created_at, updated_at`,
		id, in.RulesetID, in.Name, in.NameCN, in.StorageRule, in.RegistryRule, string(varsJSON), actor.ID).
		Scan(&item.ID, &item.RulesetID, &item.Name, &item.NameCN, &item.StorageRule, &item.RegistryRule, &item.Variables, &item.Creator, &item.Updater, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) {
			switch pqErr.Code {
			case "23505":
				httpx.Fail(w, http.StatusConflict, "规则名称已存在")
				return
			case "23503":
				httpx.FailField(w, "rulesetId", "所属规则集不存在")
				return
			}
		}
		httpx.InternalError(w, err)
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-rule.create", ResourceType: "delivery.artifact_rule", ResourceID: item.ID, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s UnifiedArtifactRulesService) UpdateRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var in ArtifactRuleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.RulesetID = strings.TrimSpace(in.RulesetID)
	in.Name = strings.TrimSpace(in.Name)
	in.NameCN = strings.TrimSpace(in.NameCN)
	in.StorageRule = strings.TrimSpace(in.StorageRule)
	in.RegistryRule = strings.TrimSpace(in.RegistryRule)
	var fe httpx.FieldErrors
	if in.RulesetID == "" {
		fe.Add("rulesetId", "请选择所属规则集")
	}
	if !ruleEnglish.MatchString(in.Name) {
		fe.Add("name", "规则编码不能为空且须由英文、数字、下划线或短横线组成")
	}
	if !ruleChinese.MatchString(in.NameCN) {
		fe.Add("nameCn", "规则中文名称不能为空且须符合命名规则")
	}
	if !rulePattern.MatchString(in.StorageRule) {
		fe.Add("storageRule", "对象存储规则格式错误")
	}
	if in.RegistryRule != "" && !rulePattern.MatchString(in.RegistryRule) {
		fe.Add("registryRule", "镜像仓库规则格式错误")
	}
	varsJSON, err := ruleVariables(in.Variables)
	if err != nil {
		fe.Add("variables", err.Error())
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	var item ArtifactRuleRecord
	err = db.QueryRowContext(r.Context(), `UPDATE delivery_artifact_rules
 SET ruleset_id=$2, name=$3, name_cn=$4, storage_rule=$5, registry_rule=$6, variables=$7, updater=$8, updated_at=now()
 WHERE id=$1
 RETURNING id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables, creator, updater, created_at, updated_at`,
		id, in.RulesetID, in.Name, in.NameCN, in.StorageRule, in.RegistryRule, string(varsJSON), actor.ID).
		Scan(&item.ID, &item.RulesetID, &item.Name, &item.NameCN, &item.StorageRule, &item.RegistryRule, &item.Variables, &item.Creator, &item.Updater, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "规则不存在")
		return
	}
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) {
			switch pqErr.Code {
			case "23505":
				httpx.Fail(w, http.StatusConflict, "规则名称已存在")
				return
			case "23503":
				httpx.FailField(w, "rulesetId", "所属规则集不存在")
				return
			}
		}
		httpx.InternalError(w, err)
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-rule.update", ResourceType: "delivery.artifact_rule", ResourceID: item.ID, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s UnifiedArtifactRulesService) DeleteRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	res, err := db.ExecContext(r.Context(), `DELETE FROM delivery_artifact_rules WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "规则不存在")
		return
	}
	if s.ControlDB != nil {
		_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
			ProjectID: project, ActorID: actor.ID, ActorName: actor.ID,
			Action: "delivery.artifact-rule.delete", ResourceType: "delivery.artifact_rule", ResourceID: id, Outcome: "success",
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "artifact_rule_status", Operations: map[string]openapi.OperationOverride{
		"POST /environments/{project}/artifact-rulesets": {SuccessStatus: "201"},
		"POST /environments/{project}/artifact-rules":    {SuccessStatus: "201"},
	}})
}
