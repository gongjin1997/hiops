package configcenter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lib/pq"
)

// Schema stores the five source index families and preserves their document IDs.
const Schema = `
CREATE TABLE legacy_config_center_docs(
  kind text NOT NULL CHECK (kind IN ('ops_configlabel_t','ops_configparams_t','ops_configgrouplabel_t','ops_monitor_view_t','dp_metaresource_t')),
  id text NOT NULL,
  sequence bigint GENERATED ALWAYS AS IDENTITY,
  payload jsonb NOT NULL CHECK (jsonb_typeof(payload)='object'),
  PRIMARY KEY(kind,id)
);
CREATE INDEX legacy_config_center_app ON legacy_config_center_docs(kind,(payload->>'appId'));
CREATE INDEX legacy_config_center_conf ON legacy_config_center_docs(kind,(payload->>'confId'));
CREATE INDEX legacy_config_center_meta_parent ON legacy_config_center_docs(kind,(payload->>'sourceParentId'));
`

const searchLimit = 9999

type document = map[string]any

type collection struct {
	index, idField, sortField string
}

var (
	labels   = collection{"ops_configlabel_t", "confId", "lastUpdatedDate"}
	configs  = collection{"ops_configparams_t", "paramsId", "createdDate"}
	groups   = collection{"ops_configgrouplabel_t", "groupId", "createdDate"}
	views    = collection{"ops_monitor_view_t", "mvId", "createdDate"}
	metadata = collection{"dp_metaresource_t", "sourceId", "createDate"}
)

var entityFields = map[collection]string{
	labels:   "confId labelName attribute appId appName createdBy createdDate lastUpdatedBy lastUpdatedDate configs",
	configs:  "paramsId confId name key type value desc createdBy createdDate lastUpdatedBy lastUpdatedDate",
	groups:   "groupId groupName attribute appId createdBy createdDate lastUpdatedBy lastUpdatedDate type",
	views:    "mvId mvName mvBody appId createdBy createdDate lasterUpdateBy lasterUpdateDate",
	metadata: "sourceId sourceName appId sourceType isUsed isShare sourceParentId sourceParentCode sourceGrandId sourceGrandCode sourceObj type createBy createDate lastUpdateBy lastUpdateDate",
}

// The Java DAOs convert _source to typed entities for most reads. Use the
// complete stored JSON for term matching, then apply that boundary for output.
func entity(kind collection, row document) document {
	out := document{}
	for _, field := range strings.Fields(entityFields[kind]) {
		if value := row[field]; value != nil {
			out[field] = value
		}
	}
	if kind == labels && out["configs"] != nil {
		items := array(out["configs"])
		configsList := make([]document, 0, len(items))
		for _, item := range items {
			configsList = append(configsList, entity(configs, object(item)))
		}
		out["configs"] = configsList
	}
	return out
}

type dbRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Import preserves payload fields from a source index, including fields from
// older documents that were not emitted by the 1.9.13.297 entity serializers.
func (s *Store) Import(ctx context.Context, index string, record map[string]any) error {
	for _, kind := range []collection{labels, configs, groups, views, metadata} {
		if kind.index == index {
			return insert(ctx, s.db, kind, record)
		}
	}
	return fmt.Errorf("unknown config-center index %q", index)
}

func insert(ctx context.Context, db dbRunner, kind collection, row document) error {
	id := text(row[kind.idField])
	if id == "" {
		return errors.New("missing document id")
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3)
 ON CONFLICT(kind,id) DO UPDATE SET payload=EXCLUDED.payload`, kind.index, id, raw)
	return err
}

func patch(ctx context.Context, db dbRunner, kind collection, id string, row document) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	// Elasticsearch merges objects in a partial document, while arrays and scalars replace.
	previous, err := get(ctx, db, kind, id)
	if err != nil {
		return err
	}
	if previous == nil {
		return sql.ErrNoRows
	}
	merge(previous, row)
	return insert(ctx, db, kind, previous)
}

func merge(base, patch document) {
	for k, v := range patch {
		if v == nil {
			continue
		}
		if obj, ok := v.(map[string]any); ok {
			if original, ok := base[k].(map[string]any); ok {
				merge(original, obj)
				continue
			}
		}
		base[k] = v
	}
}

type (
	Document   = document
	Collection = collection
	DBRunner   = dbRunner
)

var (
	LabelsCollection   = labels
	ConfigsCollection  = configs
	GroupsCollection   = groups
	ViewsCollection    = views
	MetadataCollection = metadata
)

func (c collection) Index() string { return c.index }

func GetDocument(ctx context.Context, db dbRunner, kind collection, id string) (document, error) {
	return get(ctx, db, kind, id)
}
func InsertDocument(ctx context.Context, db dbRunner, kind collection, row document) error {
	return insert(ctx, db, kind, row)
}

func get(ctx context.Context, db dbRunner, kind collection, id string) (document, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT payload FROM legacy_config_center_docs WHERE kind=$1 AND id=$2`, kind.index, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}

func find(ctx context.Context, db dbRunner, kind collection, filter document, ascending bool, offset, size int) ([]document, error) {
	where, args := whereClause(kind, filter)
	direction := " DESC"
	if ascending {
		direction = " ASC"
	}
	args = append(args, kind.sortField, size, offset)
	query := fmt.Sprintf(`SELECT payload FROM legacy_config_center_docs%[1]s ORDER BY (payload->>$%[2]d) COLLATE "C"%[3]s NULLS LAST, sequence LIMIT $%[4]d OFFSET $%[5]d`,
		where, len(args)-2, direction, len(args)-1, len(args))
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]document, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		row, err := decodeDocument(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func remove(ctx context.Context, db dbRunner, kind collection, filter document) error {
	where, args := whereClause(kind, filter)
	if len(args) < 2 {
		return errors.New("missing delete identifier")
	}
	_, err := db.ExecContext(ctx, `DELETE FROM legacy_config_center_docs`+where, args...)
	return err
}

func whereClause(kind collection, filter document) (string, []any) {
	where := " WHERE kind=$1"
	args := []any{kind.index}
	keys := make([]string, 0, len(filter))
	for key := range filter {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		match := filter[key]
		if match == nil || match == "" {
			continue
		}
		args = append(args, pq.Array(strings.Split(key, ".")))
		field := fmt.Sprintf("payload #>> $%d::text[]", len(args))
		if items, ok := match.([]any); ok {
			if len(items) == 0 {
				args = args[:len(args)-1]
				continue
			}
			terms := make([]string, len(items))
			for i, item := range items {
				terms[i] = text(item)
			}
			args = append(args, pq.Array(terms))
			where += fmt.Sprintf(" AND (%s) = ANY($%d)", field, len(args))
		} else {
			args = append(args, text(match))
			where += fmt.Sprintf(" AND (%s) = $%d", field, len(args))
		}
	}
	return where, args
}

// PushSchema and DestinationSchema are historical migration DDLs preserved for
// migration checksum stability; legacy_cmdb_push will be dropped in P4-04/P4-12.
const PushSchema = `
CREATE TABLE legacy_cmdb_push (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 app_id text NOT NULL, actor text NOT NULL, payload jsonb NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN('pending','sending','delivered','failed','unknown')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 started_at timestamptz, finished_at timestamptz, last_error text
);
CREATE INDEX legacy_cmdb_pending_push ON legacy_cmdb_push(id) WHERE state='pending';`

const DestinationSchema = `ALTER TABLE legacy_cmdb_push ADD COLUMN destination text NOT NULL DEFAULT 'gateway' CHECK(destination IN ('gateway','native'));`
