package legacydelivery

import (
	"bytes"
	"encoding/json"
	"io"
	"liveops/internal/legacymodel"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// ModelGateway is the fixed runtime used by the old service catalog to query and import monitoring templates.
type ModelGateway struct{ Endpoint, AppID, UserID, QueryKey, ImportKey string }

// CatalogModels shares the current environment's AppDeploy catalog with
// service configuration. A deployment may explicitly select a remote gateway.
type CatalogModels interface {
	QueryMonitoringTemplates(http.ResponseWriter, *http.Request, map[string]any)
	ImportMonitoringTemplate(*http.Request, []byte, string, string) (string, error)
}

func registerModels(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	g := opts.Models
	for _, action := range []string{"query", "import"} {
		mountExact(mux, wrap, "POST", CatalogPrefix+"/script/"+action, func(w http.ResponseWriter, r *http.Request) {
			key := g.QueryKey
			headers := http.Header{}
			var body object
			if action == "query" {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					legacymodel.Write(w, r, systemError())
					return
				}
				parsed, p := legacymodel.ParseJSON(string(raw), '{')
				if p != "" {
					legacymodel.Write(w, r, bad(p+"  请检查参数中的JSON类型参数"))
					return
				}
				v := asObject(parsed)
				if v == nil {
					legacymodel.Write(w, r, result{Code: "201", Message: "api请求数据解析失败"})
					return
				}
				body = object{}
				for _, k := range []string{"appId", "amId", "amName", "amType", "pageNum", "pageSize"} {
					if val := v[k]; val != nil {
						body[k] = val
					}
				}
				if app := r.Header.Get("appid"); app != "" {
					body["appId"] = app
					headers.Set("Ops-Appid", app)
				} else if val := str(v["appId"]); val != "" {
					headers.Set("Ops-Appid", val)
				}
			} else {
				key = g.ImportKey
				path := r.URL.Query().Get("path")
				if strings.TrimSpace(path) == "" {
					legacymodel.Write(w, r, bad("path不能为空"))
					return
				}
				body = object{"jsonPath": path}
				if r.URL.Query().Has("bucketName") {
					body["bucket"] = r.URL.Query().Get("bucketName")
				}
			}
			if g == (ModelGateway{}) && opts.CatalogModels != nil {
				if action == "query" {
					opts.CatalogModels.QueryMonitoringTemplates(w, r, body)
				} else {
					importMonitoringFile(w, r, opts, str(body["bucket"]), str(body["jsonPath"]))
				}
				return
			}
			u, err := url.Parse(g.Endpoint)
			if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || key == "" {
				legacymodel.Write(w, r, bad("模板集成未配置"))
				return
			}
			raw, _ := json.Marshal(body)
			req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, u.String(), bytes.NewReader(raw))
			if err != nil {
				legacymodel.Write(w, r, systemError())
				return
			}
			req.Header = headers
			req.Header.Set("appKey", key)
			req.Header.Set("appid", g.AppID)
			req.Header.Set("userid", g.UserID)
			req.Header.Set("Content-Type", "application/json")
			client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			res, err := client.Do(req)
			if err != nil {
				legacymodel.Write(w, r, systemError())
				return
			}
			defer res.Body.Close()
			raw, err = io.ReadAll(res.Body)
			if err != nil {
				legacymodel.Write(w, r, systemError())
				return
			}
			if res.StatusCode < 200 || res.StatusCode >= 300 {
				msg := "liveops查询模型列表失败，"
				if action == "import" {
					msg = "liveops导入模板失败，"
				}
				legacymodel.Write(w, r, bad(msg+string(raw)))
				return
			}
			parsed, p := legacymodel.ParseJSON(string(raw), '{')
			if p != "" {
				legacymodel.Write(w, r, bad(p+"  请检查参数中的JSON类型参数"))
				return
			}
			v := asObject(parsed)
			if str(v["code"]) != "200" {
				legacymodel.Write(w, r, bad(document(v)))
				return
			}
			if action == "query" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
				return
			}
			data := asObject(v["data"])
			if len(data) == 0 {
				legacymodel.Write(w, r, bad(document(v)))
				return
			}
			if !strings.EqualFold(str(data["type"]), "model") {
				legacymodel.Write(w, r, bad("拨测脚本只支持模板"))
				return
			}
			if str(data["id"]) == "" {
				legacymodel.Write(w, r, bad("模板id不能为空"))
				return
			}
			legacymodel.Write(w, r, result{Code: "200", Data: str(data["id"]), Message: "导入成功"})
		})
	}
}

func importMonitoringFile(w http.ResponseWriter, r *http.Request, opts Options, bucket, key string) {
	if !strings.EqualFold(path.Ext(key), ".json") {
		legacymodel.Write(w, r, bad("请选择模板 JSON 文件"))
		return
	}
	source, finish, allowed := libraryFileOptions(w, r, opts, bucket, true)
	if !allowed {
		return
	}
	defer finish()
	file, size, err := openProjectFile(r.Context(), source, bucket, key)
	if err != nil {
		legacymodel.Write(w, r, bad("当前环境无法读取所选拨测模板"))
		return
	}
	const maxTemplateSize = 16 << 20
	if size > maxTemplateSize {
		file.Close()
		legacymodel.Write(w, r, bad("拨测模板超过 16 MiB"))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxTemplateSize+1))
	closeErr := file.Close()
	finish()
	if err != nil || closeErr != nil || len(raw) > maxTemplateSize || size >= 0 && int64(len(raw)) != size {
		legacymodel.Write(w, r, bad("拨测模板过大或未完整读取"))
		return
	}
	mode := "obs"
	if opts.VersionSourceDir != "" {
		mode = "sfs"
		key = path.Join(bucket, key)
	}
	id, err := opts.CatalogModels.ImportMonitoringTemplate(r, raw, key, mode)
	if err != nil {
		legacymodel.Write(w, r, bad(err.Error()))
		return
	}
	legacymodel.Write(w, r, result{Code: "200", Data: id, Message: "导入成功"})
}
