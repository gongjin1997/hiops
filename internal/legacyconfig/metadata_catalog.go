package legacyconfig

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacymodel"
)

// MetadataSchema installs the original configuration metadata relation.
const MetadataSchema = `
CREATE TABLE config_metadata (
 id varchar(64) PRIMARY KEY,
 name varchar(255), source varchar(64), classification varchar(64), group_name varchar(64),
 sort_no bigint, content_type varchar(64), content text, tip text,
 created_by varchar(64), created_time timestamp,
 last_updated_by varchar(64), last_updated_time timestamp,
 description varchar(255)
);
CREATE INDEX config_metadata_sort ON config_metadata (source,group_name,sort_no,id);
CREATE INDEX config_metadata_recent ON config_metadata (last_updated_time DESC,id);
CREATE INDEX config_metadata_name_source ON config_metadata (source,name);
`

const metadataColumns = "id,name,source,classification,group_name,sort_no,content_type,content,tip,created_by,created_time,last_updated_by,last_updated_time,description"

var metadataName = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._-]+$`)

type configMetadataRow struct {
	ID              *string `json:"id"`
	Name            *string `json:"name"`
	Source          *string `json:"source"`
	Classification  *string `json:"classification"`
	GroupName       *string `json:"groupName"`
	SortNo          *int64  `json:"sortNo"`
	ContentType     *string `json:"contentType"`
	Content         *string `json:"content"`
	Tip             *string `json:"tip"`
	CreatedBy       *string `json:"createdBy"`
	CreatedTime     *string `json:"createdTime"`
	LastUpdatedBy   *string `json:"lastUpdatedBy"`
	LastUpdatedTime *string `json:"lastUpdatedTime"`
	Description     *string `json:"description"`
}

func readConfigMetadata(row interface{ Scan(...any) error }) (configMetadataRow, error) {
	var m configMetadataRow
	var created, updated *time.Time
	err := row.Scan(&m.ID, &m.Name, &m.Source, &m.Classification, &m.GroupName, &m.SortNo,
		&m.ContentType, &m.Content, &m.Tip, &m.CreatedBy, &created, &m.LastUpdatedBy, &updated, &m.Description)
	m.CreatedTime, m.LastUpdatedTime = dateView(created), dateView(updated)
	return m, err
}

type metadataPage struct {
	List      []configMetadataRow `json:"list"`
	PageNum   int                 `json:"pageNum"`
	PageSize  int                 `json:"pageSize"`
	Total     int                 `json:"total"`
	TotalPage int                 `json:"totalPage"`
}

func (s service) listMetadata(r *http.Request) response {
	return s.queryMetadata(r, false)
}

func (s service) allMetadata(r *http.Request) response {
	return s.queryMetadata(r, true)
}

func (s service) queryMetadata(r *http.Request, all bool) response {
	query := r.URL.Query()
	conditions := []string{"true"}
	args := []any{}
	add := func(condition string, v string) {
		args = append(args, v)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	for _, column := range []struct{ key, field string }{
		{"id", "id"}, {"name", "name"}, {"source", "source"}, {"classification", "classification"},
		{"groupName", "group_name"}, {"contentType", "content_type"},
	} {
		if value := query.Get(column.key); strings.TrimSpace(value) != "" {
			add(column.field+"=$%d", value)
		}
	}
	if keyword := query.Get("keyword"); strings.TrimSpace(keyword) != "" {
		add("(position($%[1]d in coalesce(content,''))>0 OR position($%[1]d in coalesce(tip,''))>0)", keyword)
	}
	where := " WHERE " + strings.Join(conditions, " AND ")
	order := "last_updated_time DESC NULLS LAST,id"
	if all {
		order = "source ASC NULLS LAST,group_name ASC NULLS LAST,sort_no ASC NULLS LAST,id"
	}
	base := "SELECT " + metadataColumns + " FROM config_metadata" + where + " ORDER BY " + order
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	page := metadataPage{List: []configMetadataRow{}}
	if !all {
		page.PageNum, err = strconv.Atoi(query.Get("pageNum"))
		if err != nil || page.PageNum < 1 || page.PageNum > 1_000_000 {
			return fail("pageNum不能为空")
		}
		page.PageSize, err = strconv.Atoi(query.Get("pageSize"))
		if err != nil || page.PageSize < 1 || page.PageSize > 10_000 {
			return fail("pageSize不能为空")
		}
		if err := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM config_metadata"+where, args...).Scan(&page.Total); err != nil {
			return databaseFailure()
		}
		page.TotalPage = (page.Total + page.PageSize - 1) / page.PageSize
		args = append(args, page.PageSize, (page.PageNum-1)*page.PageSize)
		base += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	rows, err := tx.QueryContext(r.Context(), base, args...)
	if err != nil {
		return databaseFailure()
	}
	defer rows.Close()
	for rows.Next() {
		record, err := readConfigMetadata(rows)
		if err != nil {
			return databaseFailure()
		}
		page.List = append(page.List, record)
	}
	if err := rows.Err(); err != nil {
		return databaseFailure()
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	if all {
		return success(page.List)
	}
	return success(page)
}

func metadataInput(r *http.Request, update bool) (configMetadataRow, *response) {
	raw, problem := readBody(r)
	if problem != nil {
		return configMetadataRow{}, problem
	}
	in := matchBodyFields(raw, "id", "name", "source", "classification", "groupName", "sortNo", "contentType", "content", "tip", "description")
	m := configMetadataRow{
		ID: jsonString(in["id"]), Name: jsonString(in["name"]), Source: jsonString(in["source"]),
		Classification: jsonString(in["classification"]), GroupName: jsonString(in["groupName"]), ContentType: jsonString(in["contentType"]),
		Content: jsonString(in["content"]), Tip: jsonString(in["tip"]), Description: jsonString(in["description"]),
	}
	for _, field := range []struct {
		text    *string
		label   string
		needed  bool
		maximum int
	}{{m.ID, "id", update, 64}, {m.Name, "name", true, 255}, {m.Source, "source", true, 64},
		{m.Classification, "分类", true, 64}, {m.GroupName, "分组", true, 64},
		{m.ContentType, "内容类型", true, 64}, {m.Description, "描述", false, 255}} {
		if field.needed && strings.TrimSpace(value(field.text)) == "" {
			return m, new(fail(field.label + "不能为空"))
		}
		if javaStringLength(value(field.text)) > field.maximum {
			return m, new(fail(fmt.Sprintf("%s长度不能超过%d个字符", field.label, field.maximum)))
		}
	}
	if !metadataName.MatchString(value(m.Name)) {
		return m, new(fail("名称只能由中文、英文、数字和._-组成"))
	}
	if in["sortNo"] != nil {
		sortNo, err := strconv.ParseInt(fmt.Sprint(in["sortNo"]), 10, 32)
		if err != nil || sortNo < 1 || sortNo > 999 {
			return m, new(fail("排序必须介于1和999"))
		}
		m.SortNo = &sortNo
	}
	return m, nil
}

func (s service) createMetadata(r *http.Request) response {
	return s.changeMetadata(r, false)
}

func (s service) updateMetadata(r *http.Request) response {
	return s.changeMetadata(r, true)
}

func (s service) changeMetadata(r *http.Request, update bool) response {
	m, problem := metadataInput(r, update)
	if problem != nil {
		return *problem
	}
	actor := r.Header.Get("userid")
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), "SELECT pg_advisory_xact_lock(17461402)"); err != nil {
		return databaseFailure()
	}
	id := value(m.ID)
	if !update {
		id, err = legacymodel.NewID()
		if err != nil {
			return systemFailure()
		}
	}
	if err := metadataUnique(r.Context(), tx, m, id); err != nil {
		if errors.Is(err, errDuplicateMetadata) {
			if update {
				return legacyError("修改元数据关键字（来源+名字）重复")
			}
			return legacyError("新增元数据关键字（来源+名字）重复")
		}
		return databaseFailure()
	}
	params := []any{id, m.Name, m.Source, m.Classification, m.GroupName, m.SortNo, m.ContentType, m.Content, m.Tip, actor, m.Description}
	if update {
		_, err := tx.ExecContext(r.Context(), `UPDATE config_metadata SET name=$2, source=$3, classification=$4, group_name=$5,
sort_no=coalesce($6,sort_no), content_type=$7, content=coalesce($8,content), tip=coalesce($9,tip), last_updated_by=$10,
last_updated_time=now(), description=coalesce($11,description) WHERE id=$1`, params...)
		if err != nil {
			return databaseFailure()
		}
	} else {
		if _, err := tx.ExecContext(r.Context(), "INSERT INTO config_metadata("+metadataColumns+
			") VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now(),$10,now(),$11)", params...); err != nil {
			return databaseFailure()
		}
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	if update {
		return success(nil)
	}
	return success(id)
}

var errDuplicateMetadata = errors.New("configuration metadata key is already in use")

func metadataUnique(ctx context.Context, tx *sql.Tx, m configMetadataRow, id string) error {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM config_metadata
 WHERE name=$1 AND source=$2 AND id<>$3)`, m.Name, m.Source, id).Scan(&exists)
	if err == nil && exists {
		return errDuplicateMetadata
	}
	return err
}

func (s service) deleteMetadata(r *http.Request) response {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return fail("id不能为空")
	}
	if _, err := s.db.ExecContext(r.Context(), "DELETE FROM config_metadata WHERE id=$1", id); err != nil {
		return databaseFailure()
	}
	return success(nil)
}
