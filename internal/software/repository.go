package software

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const RepositoryPrefix = store.LegacyURLPrefix + "/foundation/api/software-repository"

func (s service) registerRepository(m *http.ServeMux, wrap func(http.Handler) http.Handler) {
	for _, op := range []struct {
		pattern string
		handler http.HandlerFunc
	}{{"GET " + RepositoryPrefix + "/packages", s.fileCatalog}, {"DELETE " + RepositoryPrefix + "/delete", s.deletePackages}} {
		var h http.Handler = op.handler
		if wrap != nil {
			h = wrap(h)
		}
		m.Handle(op.pattern, h)
	}
}
func (s service) fileCatalog(w http.ResponseWriter, r *http.Request) {
	out, err := s.readPackagePage(r)
	if err != nil {
		out = values{"code": "201", "msg": "查询软件仓库失败"}
	}
	writeResult(w, r, out)
}
func (s service) readPackagePage(r *http.Request) (values, error) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := r.URL.Query()
	num, _ := strconv.ParseInt(q.Get("pageNum"), 10, 32)
	size, _ := strconv.ParseInt(q.Get("pageSize"), 10, 32)
	if num < 1 {
		num = 1
	}
	if size < 1 {
		size = 15
	}
	sourceFilter := strings.TrimSpace(q.Get("source"))
	if strings.EqualFold(sourceFilter, store.LegacyExternalArtifactSource) {
		return values{"code": "201", "msg": "已移除外部制品库来源，仅支持对象存储、本地存储与手工上传"}, nil
	}
	src := ` FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND ($2='' OR strpos(filename,$2)>0) AND ($3='' OR source=$3) AND ($4='' OR file_type=$4)`
	args := []any{stringValue(appHeader(r)), q.Get("fileName"), sourceFilter, q.Get("type")}
	if raw := q.Get("createdDate"); raw != "" {
		date, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return nil, err
		}
		src += " AND created_at::date=$5::date"
		args = append(args, date.Format("2006-01-02"))
	}
	var total int64
	if err = tx.QueryRowContext(r.Context(), "SELECT count(*)"+src, args...).Scan(&total); err != nil {
		return nil, err
	}
	const fields = `jsonb_strip_nulls(jsonb_build_object(
 'id',id,
 'fileName',nullif(filename,''),
 'version',nullif(version,''),
 'fileUrl',nullif(storage_location,''),
 'signatureUrl',nullif(signature_url,''),
 'type',nullif(file_type,''),
 'body',nullif(release_notes,''),
 'source',nullif(source,''),
 's3FileOid',nullif(s3_file_oid,''),
 'fileSize',CASE WHEN metadata ? 'rawSize' THEN metadata->>'rawSize' WHEN size_bytes > 0 THEN size_bytes::text ELSE NULL END,
 'appid',nullif(app_id,''),
 'artifactType',artifact_type,
 'digest',nullif(digest,''),
 'storageKind',storage_kind,
 'createdBy',nullif(created_by,''),
 'createdDate',to_char(created_at,'YYYY-MM-DD HH24:MI:SS'),
 'lastUpdatedBy',nullif(updated_by,''),
 'lastUpdatedDate',to_char(updated_at,'YYYY-MM-DD HH24:MI:SS')))`
	sqlText := "SELECT " + fields + src + fmt.Sprintf(" ORDER BY created_at DESC NULLS LAST,id LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	rows, err := tx.QueryContext(r.Context(), sqlText, append(args, size, (num-1)*size)...)
	if err != nil {
		return nil, err
	}
	items := []values{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		var row values
		if err = json.Unmarshal(raw, &row); err != nil {
			rows.Close()
			return nil, err
		}
		if n, e := strconv.ParseUint(stringValue(row["fileSize"]), 10, 64); e == nil {
			v := float64(n) / 1024
			unit := "KB"
			if v >= 1024 {
				v /= 1024
				unit = "MB"
			}
			if v >= 1024 {
				v /= 1024
				unit = "GB"
			}
			if v >= 1024 {
				v = float64(n)
				unit = "bytes"
			}
			row["fileSize"] = fmt.Sprintf("%.2f(%s)", v, unit)
		}
		items = append(items, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var upload string
	var hasDict bool
	if err = tx.QueryRowContext(r.Context(), `SELECT to_regclass('config_dictionaries') IS NOT NULL`).Scan(&hasDict); err != nil {
		return nil, err
	}
	if hasDict {
		err = tx.QueryRowContext(r.Context(), "SELECT coalesce((SELECT coalesce(ext_value1,value,'') FROM config_dictionaries WHERE namespace='platform' AND code='supportUploadFile'),'')").Scan(&upload)
		if err != nil {
			return nil, err
		}
	}
	if upload == "" {
		enabled := s.AllowManualUpload
		if s.ManualUploadEnabled != nil {
			if dbEnabled, configured := s.ManualUploadEnabled(r.Context()); configured {
				enabled = dbEnabled
			}
		}
		upload = strconv.FormatBool(enabled)
	}
	pages := (total + size - 1) / size
	first, last := int64(0), int64(0)
	if len(items) > 0 {
		first = (num-1)*size + 1
		last = first + int64(len(items)) - 1
	}
	return values{"code": "200", "data": values{"list": items, "pageNum": num, "pageSize": size, "total": total, "pages": pages, "size": len(items), "startRow": first, "endRow": last, "hasPreviousPage": num > 1, "hasNextPage": num < pages, "isFirstPage": num == 1, "isLastPage": num >= pages}, "search": values{"isSupperS3": s.DeleteObject != nil, "supportUploadFile": upload, "allowedSources": []string{"S3File", "Local", "ManualUpload"}}}, tx.Commit()
}
func (s service) deletePackages(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Data []struct {
			ID   string `json:"id"`
			URL  string `json:"fileUrl"`
			Name string `json:"fileName"`
		} `json:"data"`
	}
	if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); e != nil || in.Data == nil {
		writeResult(w, r, values{"code": "201", "msg": "[data] can not be null!"})
		return
	}
	failures := []values{}
	for _, item := range in.Data {
		msg, e := s.deleteCatalogFile(r, item.ID, item.URL)
		if e != nil {
			msg = "文件删除失败，请核对仓库回执"
		}
		if msg != "" {
			failures = append(failures, values{"fileName": item.Name, "msg": msg})
		}
	}
	out := values{"code": "200", "msg": "文件删除成功."}
	if len(failures) > 0 {
		out["failRecords"] = failures
		if len(failures) == len(in.Data) {
			out["msg"] = "文件删除失败."
		} else {
			out["msg"] = "文件部分删除成功."
		}
	}
	writeResult(w, r, out)
}
func (s service) deleteCatalogFile(r *http.Request, id, key string) (string, error) {
	if key == "" {
		return "该文件的[fileUrl]不能为空！", nil
	}
	ctx := r.Context()
	app := stringValue(appHeader(r))
	tx, e := s.begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	var found, ref, isRelease bool
	e = tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$2 AND ($3='' OR id=$3)),
 EXISTS(SELECT 1 FROM software_artifacts f WHERE f.artifact_type <> 'software_version' AND f.app_id=$1 AND f.storage_location=$2 AND (
  EXISTS(SELECT 1 FROM software_artifacts v WHERE v.artifact_type='software_version' AND v.metadata->>'linkedArtifactId'=f.id)
  OR jsonb_array_length(coalesce(f.metadata->'externalRefs','[]'::jsonb)) > 0
 )),
 EXISTS(SELECT 1 FROM software_artifacts WHERE artifact_type = 'release' AND app_id=$1 AND storage_location=$2 AND ($3='' OR id=$3))`, app, key, id).Scan(&found, &ref, &isRelease)
	if e != nil {
		return "", e
	}
	if !found {
		return "该文件不存在！", nil
	}
	if isRelease {
		return "已发布的制品不可删除!", nil
	}
	if ref {
		return "该文件被其他业务使用，不能被删除!", nil
	}
	// An absolute release artifact key has a scoped owner. A caller can never
	// use a catalog row to ask the object store to remove another app's object.
	if !strings.HasPrefix(key, app+"/") {
		return "文件不属于当前应用", nil
	}
	if s.DeleteObject == nil {
		return "制品仓库删除接口未配置", nil
	}
	if err := s.DeleteObject(ctx, app, key); err != nil {
		return "制品仓库删除结果待核对", nil
	}
	_, e = tx.ExecContext(ctx, "DELETE FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$2", app, key)
	if e != nil {
		return "", e
	}
	if env := r.PathValue("project"); env != "" {
		if _, e = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,'software.file.delete',$3)", env, r.Header.Get("userid"), key); e != nil {
			return "", e
		}
		if e = recordSoftwareAudit(ctx, tx, env, r.Header.Get("userid"), "software.file.delete", "software", key, "", nil); e != nil {
			return "", e
		}
	}
	return "", tx.Commit()
}
