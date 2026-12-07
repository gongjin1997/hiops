package legacyconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacymodel"
)

type environmentParameter struct {
	AppID       string  `json:"appid"`
	Key         *string `json:"key,omitempty"`
	Value       *string `json:"value,omitempty"`
	Description *string `json:"description,omitempty"`
	Encrypt     *bool   `json:"encrypt,omitempty"`
}

type parameterConflict struct {
	ConfigID string         `json:"cfgId"`
	AppID    string         `json:"appId"`
	Key      string         `json:"key"`
	Raw      map[string]any `json:"keyValue"`
}

type environmentFile struct {
	Parameters []environmentParameter         `json:"configEnv"`
	Conflicts  map[string][]parameterConflict `json:"failSet"`
}

func (s service) environmentParameters(r *http.Request) (environmentFile, string, *response) {
	app, problem := appID(r)
	if problem != nil {
		return environmentFile{}, "", problem
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return environmentFile{}, "", new(databaseFailure())
	}
	defer tx.Rollback()
	var code string
	var ids *string
	err = tx.QueryRowContext(ctx, "SELECT coalesce(code,''),config_list FROM config_env WHERE id=$1 AND appid=$2", r.PathValue("id"), app).Scan(&code, &ids)
	if err == sql.ErrNoRows || err == nil && len(splitConfigIDs(ids)) == 0 {
		return environmentFile{}, "", new(legacyError("环境不存在或者没有相关的配置列表"))
	}
	if err != nil {
		return environmentFile{}, "", new(databaseFailure())
	}
	file, err := readEnvironmentParameters(ctx, tx, app, splitConfigIDs(ids))
	if err != nil {
		return environmentFile{}, "", new(legacyError("读取环境配置失败"))
	}
	if err := tx.Commit(); err != nil {
		return environmentFile{}, "", new(databaseFailure())
	}
	return file, code, nil
}

func readEnvironmentParameters(ctx context.Context, tx *sql.Tx, app string, ids []string) (environmentFile, error) {
	out := environmentFile{Parameters: []environmentParameter{}, Conflicts: map[string][]parameterConflict{}}
	rows, err := tx.QueryContext(ctx, `SELECT id,coalesce(appid,''),coalesce(config,'')
 FROM config_cfg WHERE id=ANY($1) AND appid IN ($2,'All','ALL')
 ORDER BY array_position($1::varchar[], id)`, pq.Array(ids), app)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	type parameterKey struct{ App, Key string }
	all := make(map[parameterKey][]parameterConflict)
	for rows.Next() {
		var id, owner, config string
		if err := rows.Scan(&id, &owner, &config); err != nil {
			return out, err
		}
		if strings.TrimSpace(config) == "" {
			continue
		}
		content, message := legacymodel.ParseJSON(config, '[')
		if message != "" {
			return out, fmt.Errorf("invalid configuration array")
		}
		items, ok := content.([]any)
		if !ok {
			return out, fmt.Errorf("invalid configuration array")
		}
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				return out, fmt.Errorf("invalid configuration row")
			}
			encrypt, err := bodyBool(item["encrypt"])
			if err != nil {
				return out, err
			}
			parameter := environmentParameter{AppID: owner, Key: jsonString(item["key"]), Value: jsonString(item["value"]), Description: jsonString(item["description"]), Encrypt: encrypt}
			key := value(parameter.Key)
			entry := parameterKey{owner, key}
			out.Parameters = append(out.Parameters, parameter)
			all[entry] = append(all[entry], parameterConflict{ConfigID: id, AppID: owner, Key: key, Raw: item})
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for key, entries := range all {
		if len(entries) > 1 {
			out.Conflicts[key.Key] = append(out.Conflicts[key.Key], entries...)
		}
	}
	return out, nil
}

func (s service) viewEnvironmentFile(r *http.Request) response {
	file, _, problem := s.environmentParameters(r)
	if problem != nil {
		return *problem
	}
	return success(file)
}

func conflictNames(file environmentFile) string {
	keys := make([]string, 0, len(file.Conflicts))
	for key := range file.Conflicts {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return "[" + strings.Join(keys, ", ") + "]"
}

func (s service) exportEnvironmentFile(w http.ResponseWriter, r *http.Request) {
	file, code, problem := s.environmentParameters(r)
	if problem != nil {
		legacymodel.Write(w, r, *problem)
		return
	}
	if len(file.Conflicts) != 0 {
		legacymodel.Write(w, r, legacyError("配置中Key存在冲突"+conflictNames(file)))
		return
	}
	if len(file.Parameters) == 0 {
		legacymodel.Write(w, r, legacyError("导出配置参数不能为空"))
		return
	}
	for i, entry := range file.Parameters {
		if entry.Value != nil {
			owner := entry.AppID
			if strings.EqualFold(owner, "all") {
				owner = "ALL"
			}
			clear := legacydelivery.RevealExportValue(value(entry.Value), owner, value(entry.Key), s.environmentOptions.CredentialKey)
			file.Parameters[i].Value = &clear
		}
	}
	name := code + "_" + currentTime().Format("20060102150405") + ".json"
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if r.Method != http.MethodHead {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(file.Parameters)
	}
}

const environmentFileLimit = 4 << 20

// SensitiveEnvironmentFile limits previews, exports and writes that can contain secret values.
func SensitiveEnvironmentFile(r *http.Request) bool {
	for _, scope := range []string{"/env/viewcheck/", "/env/export/", "/env/import/", "/env/put/"} {
		if strings.HasPrefix(r.URL.Path, Prefix+scope) {
			return true
		}
	}
	return false
}

func readEnvironmentFile(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, environmentFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > environmentFileLimit {
		return nil, errors.New("环境文件过大")
	}
	return data, nil
}

func parseEnvironmentImport(data []byte) ([]environmentParameter, *response) {
	var parameters []environmentParameter
	v, message := legacymodel.ParseJSON(string(data), '[')
	if message != "" {
		return nil, new(jsonFailure(message))
	}
	normalized, err := json.Marshal(v)
	if err != nil || json.Unmarshal(normalized, &parameters) != nil {
		return nil, new(unreadableBody())
	}
	return parameters, nil
}

func (s service) restoreEnvironmentFile(r *http.Request, app string, parameters []environmentParameter, resultText string) response {
	for _, item := range parameters {
		if item.AppID != app && !strings.EqualFold(item.AppID, "all") {
			return legacyError("全局变量所属appid与当前应用不匹配")
		}
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	for _, item := range parameters {
		owner := item.AppID
		if strings.EqualFold(owner, "all") {
			owner = "ALL"
		}
		clear := legacydelivery.RevealExportValue(value(item.Value), owner, value(item.Key), s.environmentOptions.CredentialKey)
		out, err := legacydelivery.RestoreGlobalParameter(tx, r, owner, value(item.Key), clear, item.Description, item.Encrypt, s.environmentOptions)
		if err != nil {
			return databaseFailure()
		}
		if out.Code != "200" {
			return out
		}
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	return success(resultText)
}

func (s service) importEnvironmentBytes(r *http.Request, data []byte, empty string) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	if strings.TrimSpace(string(data)) == "" {
		return legacyError(empty)
	}
	parameters, problem := parseEnvironmentImport(data)
	if problem != nil {
		return *problem
	}
	if len(parameters) == 0 {
		return success("保存成功")
	}
	return s.restoreEnvironmentFile(r, app, parameters, fmt.Sprintf("保存成功， 导入到csb%d个全局变量", len(parameters)))
}

func (s service) importEnvironmentBody(r *http.Request) response {
	data, err := readEnvironmentFile(r.Body)
	if err != nil {
		return legacyError(err.Error())
	}
	return s.importEnvironmentBytes(r, data, "请求体不能为空")
}

func (s service) importEnvironmentUpload(r *http.Request) response {
	if r.ContentLength > (environmentFileLimit + 32768) {
		return legacyError("环境文件过大")
	}
	part, err := r.MultipartReader()
	if err != nil {
		return legacyError("上传文件为空")
	}
	for {
		field, err := part.NextPart()
		if err != nil {
			return legacyError("上传文件为空")
		}
		if field.FormName() != "file" || field.FileName() == "" {
			_ = field.Close()
			continue
		}
		data, err := readEnvironmentFile(field)
		if err != nil {
			return legacyError("读取上传json文件出错")
		}
		return s.importEnvironmentBytes(r, data, "上传文件内容不能为空")
	}
}

func (s service) importEnvironmentOBS(r *http.Request) response {
	data, err := readEnvironmentFile(r.Body)
	if err != nil {
		return unreadableBody()
	}
	var body struct {
		BucketName string `json:"bucketName"`
		FilePath   string `json:"filePath"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return unreadableBody()
	}
	if _, problem := appID(r); problem != nil {
		return *problem
	}
	storage := s.environmentOptions.Storage
	if strings.TrimSpace(body.FilePath) == "" {
		return legacyError("obs地址不能为空")
	}
	if strings.ContainsAny(body.FilePath, "\\\x00\r\n") {
		return legacyError("OBS 对象路径无效")
	}
	for _, segment := range strings.Split(body.FilePath, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return legacyError("OBS 对象路径无效")
		}
	}
	if storage.DefaultBucket == "" || body.BucketName != "" && body.BucketName != storage.DefaultBucket {
		return legacyError("OBS 存储桶未配置或不在授权范围")
	}
	content, err := storage.GetWithLimit(r.Context(), storage.DefaultBucket, body.FilePath, environmentFileLimit)
	if err != nil {
		return legacyError("读取obs配置文件失败")
	}
	return s.importEnvironmentBytes(r, content, "obs文件内容不能为空")
}

func (s service) pushEnvironmentFile(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	file, _, problem := s.environmentParameters(r)
	if problem != nil {
		return *problem
	}
	if len(file.Conflicts) != 0 {
		return fail("配置中Key存在冲突" + conflictNames(file))
	}
	if len(file.Parameters) == 0 {
		return fail("推送数据为空，推送失败")
	}
	return s.restoreEnvironmentFile(r, app, file.Parameters, fmt.Sprintf("推送到csb %d个全局变量", len(file.Parameters)))
}
