package legacysoftware

import (
	"context"
	"crypto/rand"
	"database/sql"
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
// or the original ops_file_t import.
func (s *Store) SaveFile(ctx context.Context, file File) error {
	if file.ID == "" || file.URL == "" {
		return errors.New("software file id and url are required")
	}
	var date *time.Time
	if !file.CreatedDate.IsZero() {
		date = &file.CreatedDate
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO ops_file_t(id,file_url,appid,file_name,version,source,created_date)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(id) DO UPDATE SET file_url=EXCLUDED.file_url,
 appid=EXCLUDED.appid,file_name=EXCLUDED.file_name,version=EXCLUDED.version,source=EXCLUDED.source,created_date=EXCLUDED.created_date`,
		file.ID, file.URL, nullable(file.AppID), nullable(file.Name), nullable(file.Version), nullable(file.Source), date)
	return err
}

type values = map[string]any

type mappedField struct{ property, column string }

var versionFields = []mappedField{
	{"id", "id"}, {"appid", "appid"}, {"projectId", "project_id"}, {"projectName", "project_name"},
	{"microService", "micro_service"}, {"fourType", "four_type"}, {"fourNumber", "four_number"}, {"tag", "tag"},
	{"changeContent", "change_content"}, {"fileName", "file_name"}, {"fileUrl", "file_url"},
	{"versionType", "version_type"}, {"versionNo", "version_no"}, {"source", "source"}, {"planImplementer", "plan_implementer"},
	{"releaseTime", "release_time"}, {"createdBy", "created_by"}, {"createdDate", "created_date"},
	{"lastUpdatedBy", "last_updated_by"}, {"lastUpdatedDate", "last_updated_date"},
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
	query.WriteString(" FROM ops_soft_version_manager_t WHERE true")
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
		fmt.Fprintf(&query, " AND %s = $%d", field.column, len(args))
		if field.property == "releaseTime" {
			query.WriteString("::timestamptz")
		}
	}
	return query.String(), args
}

func versionRows(ctx context.Context, db dbRunner, where string, args []any, offset, pageSize int64) ([]values, error) {
	columns := make([]string, 0, len(versionFields))
	for _, field := range versionFields {
		name := field.column
		if field.property == "releaseTime" {
			name += "::text"
		}
		columns = append(columns, name)
	}
	sqlText := "SELECT " + strings.Join(columns, ",") + where + " ORDER BY last_updated_date DESC"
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
	var fields, argsNames []string
	var args []any
	for _, field := range versionFields {
		value := row[field.property]
		if !create && (value == nil || value == "") {
			continue
		}
		args = append(args, value)
		placeholder := fmt.Sprintf("$%d", len(args))
		if field.property == "releaseTime" {
			placeholder += "::timestamptz"
		}
		fields = append(fields, field.column)
		argsNames = append(argsNames, placeholder)
	}
	if create {
		res, err := db.ExecContext(ctx, "INSERT INTO ops_soft_version_manager_t("+strings.Join(fields, ",")+
			") VALUES("+strings.Join(argsNames, ",")+")", args...)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return n, nil
	}
	set := make([]string, 0, len(fields))
	for i, column := range fields {
		set = append(set, column+"="+argsNames[i])
	}
	args = append(args, row["id"])
	res, err := db.ExecContext(ctx, "UPDATE ops_soft_version_manager_t SET "+strings.Join(set, ",")+
		fmt.Sprintf(" WHERE id=$%d", len(args)), args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func fileByURL(ctx context.Context, db dbRunner, url string) (string, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM ops_file_t WHERE file_url=$1 ORDER BY created_date DESC LIMIT 1`, url).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func referenceCount(ctx context.Context, db dbRunner, id string) (int, error) {
	var fileID *string
	err := db.QueryRowContext(ctx, `SELECT file_id FROM ops_softversion_package_relations_t WHERE external_id=$1 LIMIT 1`, id).Scan(&fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil || fileID == nil {
		return 0, err
	}
	var count int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM ops_softversion_package_relations_t WHERE file_id=$1`, *fileID).Scan(&count)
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
