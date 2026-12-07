// Package legacyconfig serves the configuration and environment controllers from ops-model.
package legacyconfig

import (
	"database/sql"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacymodel"

	"net/http"

	"time"
)

const Prefix = "/liveops/model/api"

// Register mounts the legacy model paths. The caller supplies the platform
// authorization wrapper and forwards the legacy identity headers it trusts.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, options ...legacydelivery.Options) {
	var delivery legacydelivery.Options
	if len(options) != 0 {
		delivery = options[0]
	}
	RegisterWithIaC(mux, db, wrap, delivery, nil)
}

// RegisterWithIaC mounts the same routes with the configured server-side provider.
func RegisterWithIaC(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, delivery legacydelivery.Options, client IaCProvider) {
	s := service{db: db, environmentOptions: delivery, dialing: configuredDialingProvider(), iac: client, iacModelPaths: configuredModelIaCPaths()}
	register := func(path, allow string, methods map[string]func(*http.Request) response) {
		var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := r.Method
			if method == http.MethodOptions {
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Body != nil && SensitiveEnvironmentFile(r) {
				r.Body = http.MaxBytesReader(w, r.Body, environmentFileLimit+32768)
			}
			if method == http.MethodHead {
				method = http.MethodGet
			}
			result := systemFailure()
			if f := methods[method]; f != nil {
				result = f(r)
			}
			legacymodel.Write(w, r, result)
		})
		if wrap != nil {
			handler = wrap(handler)
		}
		mux.Handle(Prefix+path, handler)
		mux.Handle(Prefix+path+"/{$}", handler)
	}
	register("/cfg", "GET,HEAD,PUT,DELETE,POST,OPTIONS", map[string]func(*http.Request) response{
		http.MethodGet: s.getCfg, http.MethodPost: s.createCfg, http.MethodPut: s.updateCfg, http.MethodDelete: s.deleteCfg,
	})
	register("/cfg/history/list", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.getCfgHistory})
	register("/cfg/history/getLatestVersion", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.getLatestVersionCfg})
	register("/config/metadata", "GET,HEAD,POST,PUT,DELETE,OPTIONS", map[string]func(*http.Request) response{
		http.MethodGet: s.listMetadata, http.MethodPost: s.createMetadata, http.MethodPut: s.updateMetadata, http.MethodDelete: s.deleteMetadata,
	})
	register("/config/metadata/all", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.allMetadata})
	register("/config/model", "GET,HEAD,POST,PUT,DELETE,OPTIONS", map[string]func(*http.Request) response{
		http.MethodGet: s.listConfigModels, http.MethodPost: s.createConfigModel,
		http.MethodPut: s.updateConfigModel, http.MethodDelete: s.deleteConfigModel,
	})
	register("/config/model/detail", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.configModelDetail})
	register("/config/model/history", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.configModelHistory})
	register("/config/model/deploy", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.listModelDeployments})
	register("/config/model/deploy/iac/log", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.modelDeploymentLog})
	register("/config/model/deploy/start", "POST,OPTIONS", map[string]func(*http.Request) response{http.MethodPost: s.startModelDeployment})
	register("/config/model/deploy/dialingTest", "POST,OPTIONS", map[string]func(*http.Request) response{http.MethodPost: s.requestModelDialing})

	register("/env/viewcheck/{id}", "GET,HEAD,OPTIONS", map[string]func(*http.Request) response{http.MethodGet: s.viewEnvironmentFile})
	register("/env/put/{id}", "PUT,OPTIONS", map[string]func(*http.Request) response{http.MethodPut: s.pushEnvironmentFile})
	register("/env/import/body", "POST,OPTIONS", map[string]func(*http.Request) response{http.MethodPost: s.importEnvironmentBody})
	register("/env/import/file", "POST,OPTIONS", map[string]func(*http.Request) response{http.MethodPost: s.importEnvironmentUpload})
	register("/env/import/obs", "POST,OPTIONS", map[string]func(*http.Request) response{http.MethodPost: s.importEnvironmentOBS})

	var export http.Handler = http.HandlerFunc(s.exportEnvironmentFile)
	if wrap != nil {
		export = wrap(export)
	}
	mux.Handle("GET "+Prefix+"/env/export/{id}", export)
	mux.Handle("GET "+Prefix+"/env/export/{id}/{$}", export)
	register("/env", "PUT,POST,GET,HEAD,DELETE,OPTIONS", map[string]func(*http.Request) response{
		http.MethodGet: s.getEnv, http.MethodPost: s.createEnv, http.MethodPut: s.updateEnv, http.MethodDelete: s.deleteEnv,
	})
}

type response = legacymodel.Response

func success(data any) response {
	if data == nil {
		data = []any{}
	}
	return response{Code: "200", Data: data, Message: "SUCCESS"}
}

func fail(message string) response { return response{Code: "201", Data: []any{}, Message: message} }

func legacyError(message string) response {
	return response{Code: "5000", Data: []any{}, Message: message}
}

func jsonFailure(message string) response {
	return legacyError(message + "  请检查参数中的JSON类型参数")
}

func systemFailure() response   { return response{Code: "201", Message: "系统错误！"} }
func databaseFailure() response { return response{Code: "201", Message: "数据操作失败！"} }
func unreadableBody() response  { return response{Code: "201", Message: "api请求数据解析失败"} }

const dateFormat = "2006-01-02 15:04:05"

func dateView(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return new(t.In(time.Local).Format(dateFormat))
}

type configValues struct {
	AppID           string  `json:"appid"`
	Code            string  `json:"code"`
	Config          string  `json:"config"`
	CreatedBy       string  `json:"createdBy"`
	CreatedTime     *string `json:"createdTime"`
	Description     string  `json:"description"`
	ID              string  `json:"id"`
	LastUpdatedBy   string  `json:"lastUpdatedBy"`
	LastUpdatedTime *string `json:"lastUpdatedTime"`
	Name            string  `json:"name"`
	Type            string  `json:"type"`
	Version         string  `json:"version"`
}

type configView struct {
	All *bool `json:"all"`
	configValues
}

type configHistoryView struct {
	configValues
	CID string `json:"cId"`
}

func (row configRecord) view() configValues {
	return configValues{
		AppID: value(row.appid), Code: value(row.code), Config: value(row.config),
		CreatedBy: value(row.createdBy), CreatedTime: dateView(row.createdTime), Description: value(row.description),
		ID: value(row.id), LastUpdatedBy: value(row.lastUpdatedBy), LastUpdatedTime: dateView(row.lastUpdatedTime),
		Name: value(row.name), Type: value(row.configType), Version: value(row.version),
	}
}

type envPage struct {
	List      []envView `json:"list"`
	PageNum   int       `json:"pageNum"`
	PageSize  int       `json:"pageSize"`
	Total     int       `json:"total"`
	TotalPage int       `json:"totalPage"`
}

type envView struct {
	AppID           string   `json:"appid"`
	Code            string   `json:"code"`
	ConfigList      []string `json:"configList"`
	CreatedBy       string   `json:"createdBy"`
	CreatedTime     *string  `json:"createdTime"`
	Description     string   `json:"description"`
	ID              string   `json:"id"`
	IsPushed        *int32   `json:"isPushed"`
	LastUpdatedBy   string   `json:"lastUpdatedBy"`
	LastUpdatedTime *string  `json:"lastUpdatedTime"`
	Name            string   `json:"name"`
	Version         *int32   `json:"version"`
}

func (row envRecord) view() envView {
	return envView{
		AppID: value(row.appid), Code: value(row.code), ConfigList: splitConfigIDs(row.configList),
		CreatedBy: value(row.createdBy), CreatedTime: dateView(row.createdTime), Description: value(row.description),
		ID: value(row.id), IsPushed: row.isPushed, LastUpdatedBy: value(row.lastUpdatedBy),
		LastUpdatedTime: dateView(row.lastUpdatedTime), Name: value(row.name), Version: row.version,
	}
}

func value[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}
