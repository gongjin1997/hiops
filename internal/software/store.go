package software

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const Schema = `
CREATE TABLE ops_soft_version_manager_t (
 id varchar(50) PRIMARY KEY,
 appid varchar(100),
 project_id text,
 project_name text,
 micro_service text,
 four_type text,
 four_number text,
 tag text,
 change_content text,
 file_name text,
 file_url text,
 version_type text,
 version_no text,
 source varchar(10),
 plan_implementer text,
 release_time timestamptz(6),
 created_by varchar(50),
 created_date timestamptz(6),
 last_updated_by varchar(50),
 last_updated_date timestamptz(6)
);
CREATE INDEX legacy_software_updated ON ops_soft_version_manager_t(last_updated_date DESC,id);
CREATE TABLE ops_file_t (
 id varchar(32) PRIMARY KEY,
 file_name varchar(1024),
 version varchar(32),
 file_url varchar(1024),
 signature_url varchar(1024),
 type varchar(32),
 body text,
 source varchar(32),
 file_md5 varchar(1024),
 s3_file_oid varchar(32),
 file_size varchar(32),
 appid varchar(100),
 created_date timestamptz(6),
 created_by varchar(32),
 last_updated_by varchar(32),
 last_updated_date timestamptz(6)
);
CREATE INDEX legacy_software_file_url ON ops_file_t(file_url,created_date DESC);
CREATE TABLE ops_softversion_package_relations_t (
 id varchar(64) PRIMARY KEY,
 file_id varchar(32),
 external_id varchar(64),
 type varchar(32),
 created_date varchar(32),
 created_by varchar(32)
);
CREATE INDEX legacy_software_file_reference ON ops_softversion_package_relations_t(file_id);
CREATE INDEX legacy_software_external_reference ON ops_softversion_package_relations_t(external_id);
`

const displayDate = "2006-01-02 15:04:05"

var releaseZone = time.FixedZone("GMT+8", 8*60*60)

type dbRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// File describes the repository metadata joined when an existing package is
// published as a software version. URL is the repository object key.
type File struct {
	ID          string
	URL         string
	AppID       string
	Name        string
	Version     string
	Source      string
	CreatedDate time.Time
}

// SaveFile registers package metadata from the repository's successful upload
// or unified software_artifacts catalog import.
func (s *Store) SaveFile(ctx context.Context, file File) error {
	if file.ID == "" || file.URL == "" {
		return errors.New("software file id and url are required")
	}
	var date *time.Time
	if !file.CreatedDate.IsZero() {
		date = &file.CreatedDate
	}
	storageKind := "object_store"
	if strings.EqualFold(file.Source, "local") {
		storageKind = "local"
	}
	artifactType := ArtifactTypeRepository
	if file.Source == "ManualUpload" {
		artifactType = ArtifactTypeManualUpload
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename,
 storage_kind, storage_location, source, created_at, updated_at
) VALUES($1,$2,$2,$3,$4,$5,$4,$6,$7,$8,coalesce($9,now()),coalesce($9,now()))
ON CONFLICT(id) DO UPDATE SET
 storage_location=EXCLUDED.storage_location,
 app_id=EXCLUDED.app_id,
 project_id=EXCLUDED.project_id,
 name=EXCLUDED.name,
 filename=EXCLUDED.filename,
 version=EXCLUDED.version,
 source=EXCLUDED.source,
 storage_kind=EXCLUDED.storage_kind,
 created_at=EXCLUDED.created_at,
 updated_at=now()`,
		file.ID, file.AppID, artifactType, file.Name, file.Version, storageKind, file.URL, file.Source, date)
	return err
}

type values = map[string]any

type mappedField struct{ property, column string }

var versionFields = []mappedField{
	{"id", "id"},
	{"appid", "nullif(app_id,'')"},
	{"projectId", "metadata->>'projectId'"},
	{"projectName", "metadata->>'projectName'"},
	{"microService", "coalesce(metadata->>'microService', nullif(name,''))"},
	{"fourType", "metadata->>'fourType'"},
	{"fourNumber", "metadata->>'fourNumber'"},
	{"tag", "metadata->>'tag'"},
	{"changeContent", "nullif(release_notes,'')"},
	{"fileName", "nullif(filename,'')"},
	{"fileUrl", "nullif(storage_location,'')"},
	{"versionType", "nullif(file_type,'')"},
	{"versionNo", "nullif(version,'')"},
	{"source", "nullif(source,'')"},
	{"planImplementer", "metadata->>'planImplementer'"},
	{"releaseTime", "metadata->>'releaseTime'"},
	{"createdBy", "nullif(created_by,'')"},
	{"createdDate", "created_at"},
	{"lastUpdatedBy", "nullif(updated_by,'')"},
	{"lastUpdatedDate", "updated_at"},
}

var deserializedFields = map[string]bool{
	"id": true, "projectId": true, "projectName": true, "microService": true, "fourType": true, "fourNumber": true,
	"tag": true, "changeContent": true, "fileName": true, "fileUrl": true, "versionType": true, "versionNo": true,
	"source": true, "planImplementer": true, "releaseTime": true,
}

var filterFields = map[string]bool{
	"id": true, "appid": true, "projectId": true, "microService": true, "fourType": true, "fourNumber": true,
	"tag": true, "changeContent": true, "fileName": true, "fileUrl": true, "versionType": true, "versionNo": true,
	"source": true, "planImplementer": true, "releaseTime": true,
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func versionQuery(filter values) (string, []any) {
	var query strings.Builder
	query.WriteString(" FROM software_artifacts WHERE artifact_type='software_version'")
	var args []any
	for _, field := range versionFields {
		if !filterFields[field.property] {
			continue
		}
		value := stringValue(filter[field.property])
		if value == "" {
			continue
		}
		args = append(args, value)
		if field.property == "releaseTime" {
			fmt.Fprintf(&query, " AND NULLIF(metadata->>'releaseTime','')::timestamptz = $%d::timestamptz", len(args))
		} else {
			fmt.Fprintf(&query, " AND %s = $%d", field.column, len(args))
		}
	}
	return query.String(), args
}

func versionRows(ctx context.Context, db dbRunner, where string, args []any, offset, pageSize int64) ([]values, error) {
	columns := make([]string, 0, len(versionFields))
	for _, field := range versionFields {
		columns = append(columns, field.column)
	}
	sqlText := "SELECT " + strings.Join(columns, ",") + where + " ORDER BY updated_at DESC"
	if pageSize > 0 {
		args = append(args, pageSize, offset)
		sqlText += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	rows, err := db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]values, 0)
	for rows.Next() {
		entity, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, entity)
	}
	return list, rows.Err()
}

func scanVersion(row *sql.Rows) (values, error) {
	strFields := make([]*string, len(versionFields))
	dates := make([]*time.Time, len(versionFields))
	args := make([]any, len(versionFields))
	for i, field := range versionFields {
		if field.property == "createdDate" || field.property == "lastUpdatedDate" {
			args[i] = &dates[i]
		} else {
			args[i] = &strFields[i]
		}
	}
	if err := row.Scan(args...); err != nil {
		return nil, err
	}
	result := values{}
	for i, field := range versionFields {
		if strFields[i] != nil {
			result[field.property] = *strFields[i]
		}
		if dates[i] != nil {
			result[field.property] = dates[i].In(releaseZone).Format(displayDate)
		}
	}
	return result, nil
}

func writeVersion(ctx context.Context, db dbRunner, row values, create bool) (int64, error) {
	metaPatch := map[string]any{}
	for _, key := range []string{"projectId", "projectName", "microService", "fourType", "fourNumber", "tag", "planImplementer"} {
		if v := stringValue(row[key]); v != "" {
			metaPatch[key] = v
		}
	}
	releaseTimeVal := stringValue(row["releaseTime"])
	if create {
		metaBytes, err := json.Marshal(metaPatch)
		if err != nil {
			return 0, err
		}
		appID := stringValue(row["appid"])
		projectID := stringValue(row["projectId"])
		if projectID == "" {
			projectID = appID
		}
		source := stringValue(row["source"])
		storageKind := "object_store"
		if strings.EqualFold(source, "local") {
			storageKind = "local"
		}
		createdAt, _ := row["createdDate"].(time.Time)
		updatedAt, _ := row["lastUpdatedDate"].(time.Time)
		if createdAt.IsZero() {
			createdAt = time.Now()
		}
		if updatedAt.IsZero() {
			updatedAt = createdAt
		}
		metaExpr := "$13::jsonb"
		args := []any{
			stringValue(row["id"]),
			projectID,
			appID,
			stringValue(row["microService"]),
			stringValue(row["versionNo"]),
			stringValue(row["fileName"]),
			storageKind,
			stringValue(row["fileUrl"]),
			source,
			stringValue(row["versionType"]),
			stringValue(row["changeContent"]),
			stringValue(row["createdBy"]),
			string(metaBytes),
			createdAt,
			stringValue(row["lastUpdatedBy"]),
			updatedAt,
		}
		if releaseTimeVal != "" {
			args = append(args, releaseTimeVal)
			metaExpr = fmt.Sprintf("$13::jsonb || jsonb_build_object('releaseTime', ($%d::timestamptz)::text)", len(args))
		}
		res, err := db.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename,
 storage_kind, storage_location, source, file_type, release_notes,
 created_by, metadata, created_at, updated_by, updated_at
) VALUES($1,$2,$3,'software_version',$4,$5,$6,$7,$8,$9,$10,$11,$12,`+metaExpr+`,$14,$15,$16)`, args...)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return n, nil
	}

	var sets []string
	var args []any
	addCol := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s=$%d", col, len(args)))
	}
	if v := stringValue(row["appid"]); v != "" {
		addCol("app_id", v)
	}
	if v := stringValue(row["projectId"]); v != "" {
		addCol("project_id", v)
	}
	if v := stringValue(row["microService"]); v != "" {
		addCol("name", v)
	}
	if v := stringValue(row["versionNo"]); v != "" {
		addCol("version", v)
	}
	if v := stringValue(row["fileName"]); v != "" {
		addCol("filename", v)
	}
	if v := stringValue(row["fileUrl"]); v != "" {
		addCol("storage_location", v)
	}
	if v := stringValue(row["source"]); v != "" {
		addCol("source", v)
		if strings.EqualFold(v, "local") {
			addCol("storage_kind", "local")
		} else {
			addCol("storage_kind", "object_store")
		}
	}
	if v := stringValue(row["versionType"]); v != "" {
		addCol("file_type", v)
	}
	if v := stringValue(row["changeContent"]); v != "" {
		addCol("release_notes", v)
	}
	if v := stringValue(row["lastUpdatedBy"]); v != "" {
		addCol("updated_by", v)
	}
	if t, ok := row["lastUpdatedDate"].(time.Time); ok && !t.IsZero() {
		addCol("updated_at", t)
	}
	if len(metaPatch) > 0 || releaseTimeVal != "" {
		metaBytes, err := json.Marshal(metaPatch)
		if err != nil {
			return 0, err
		}
		args = append(args, string(metaBytes))
		expr := fmt.Sprintf("coalesce(metadata,'{}'::jsonb) || $%d::jsonb", len(args))
		if releaseTimeVal != "" {
			args = append(args, releaseTimeVal)
			expr += fmt.Sprintf(" || jsonb_build_object('releaseTime', ($%d::timestamptz)::text)", len(args))
		}
		sets = append(sets, "metadata="+expr)
	}
	if len(sets) == 0 {
		return 0, nil
	}
	args = append(args, stringValue(row["id"]))
	res, err := db.ExecContext(ctx, "UPDATE software_artifacts SET "+strings.Join(sets, ",")+
		fmt.Sprintf(" WHERE id=$%d AND artifact_type='software_version'", len(args)), args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func fileByURL(ctx context.Context, db dbRunner, url string) (string, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM software_artifacts WHERE artifact_type <> 'software_version' AND storage_location=$1 ORDER BY created_at DESC LIMIT 1`, url).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func linkVersionArtifact(ctx context.Context, db dbRunner, versionID, artifactID string) error {
	if artifactID != "" {
		_, err := db.ExecContext(ctx, `UPDATE software_artifacts
 SET metadata = jsonb_set(coalesce(metadata,'{}'::jsonb), '{linkedArtifactId}', to_jsonb($2::text))
 WHERE id=$1 AND artifact_type='software_version'`, versionID, artifactID)
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE software_artifacts
 SET metadata = coalesce(metadata,'{}'::jsonb) - 'linkedArtifactId'
 WHERE id=$1 AND artifact_type='software_version'`, versionID)
	return err
}

func referenceCount(ctx context.Context, db dbRunner, id string) (int, error) {
	var fileID *string
	err := db.QueryRowContext(ctx, `SELECT metadata->>'linkedArtifactId' FROM software_artifacts WHERE id=$1 AND artifact_type='software_version' LIMIT 1`, id).Scan(&fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil || fileID == nil || *fileID == "" {
		return 0, err
	}
	var count int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM software_artifacts WHERE artifact_type='software_version' AND metadata->>'linkedArtifactId'=$1`, *fileID).Scan(&count)
	return count, err
}

func uuid(hyphens bool) string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&15 | 64
	id[8] = id[8]&63 | 128
	if hyphens {
		return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	}
	return fmt.Sprintf("%x", id)
}
