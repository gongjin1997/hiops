// Package legacyappreport serves the original application deployment home reports.
package legacyappreport

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
)

const (
	DeployPath   = "/liveops/opsAppDeploy/api/deploy/queryReport"
	ResourcePath = "/liveops/opsAppDeploy/api/resStack/queryReport"

	invalidPage = "pageNum或pageSize参数必须大于0的正整数!"
)

type response struct {
	Code string `json:"code"`
	Msg  string `json:"msg,omitempty"`
	Data any    `json:"data,omitempty"`
}

// Register expects wrap to authorize access and set appid and userid from the
// authenticated application and actor before calling the report handlers.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler) {
	s := store{db: db}
	register := func(path string, query reportQuery) {
		handler := wrap(reportHandler(query))
		mux.Handle("POST "+path, handler)
		mux.Handle("POST "+path+"/{$}", handler)
	}
	register(DeployPath, s.deployReport)
	register(ResourcePath, s.resourceReport)
}

type reportQuery func(r *http.Request, app, actor string) (any, error)

func reportHandler(query reportQuery) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app, actor := r.Header.Get("appid"), r.Header.Get("userid")
		if app == "" || actor == "" {
			writeReport(w, http.StatusForbidden, response{Code: "201", Msg: "缺少已授权的应用或用户"})
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		body := http.MaxBytesReader(w, r.Body, 1<<20)
		defer body.Close()
		dec := json.NewDecoder(body)
		var params map[string]json.RawMessage
		if err := dec.Decode(&params); err != nil || params == nil {
			writeBodyError(w, err)
			return
		}
		if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
			writeBodyError(w, err)
			return
		}
		if !validPage(params) {
			writeReport(w, http.StatusOK, response{Code: "201", Msg: invalidPage})
			return
		}

		data, err := query(r, app, actor)
		if errors.Is(err, errIncompleteResourceModel) {
			writeReport(w, http.StatusOK, response{Code: "201", Msg: "业务执行失败1!null"})
			return
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "application deployment report query failed", "path", r.URL.Path, "error", err)
			writeReport(w, http.StatusOK, response{Code: "201", Msg: "业务执行失败1!"})
			return
		}
		writeReport(w, http.StatusOK, response{Code: "200", Data: data})
	})
}

func validPage(params map[string]json.RawMessage) bool {
	num, size := pageValue(params["pageNum"]), pageValue(params["pageSize"])
	if num == "" || size == "" {
		return true
	}
	pageNum, numErr := strconv.ParseInt(num, 10, 32)
	pageSize, sizeErr := strconv.ParseInt(size, 10, 32)
	return numErr == nil && sizeErr == nil && pageNum > 0 && pageSize > 0
}

func pageValue(value json.RawMessage) string {
	if len(value) == 0 || string(value) == "null" {
		return ""
	}
	if value[0] == '"' {
		var s string
		_ = json.Unmarshal(value, &s) // The enclosing JSON object has been decoded.
		return s
	}
	return string(value)
}

func writeBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeReport(w, http.StatusRequestEntityTooLarge, response{Code: "201", Msg: "请求体过大"})
		return
	}
	writeReport(w, http.StatusBadRequest, response{Code: "201", Msg: "请求体必须是 JSON 对象"})
}

func writeReport(w http.ResponseWriter, status int, body response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
