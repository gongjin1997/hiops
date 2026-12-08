package app

import (
	"net/http"
	"net/url"
)

func (s *Server) iacGet(r *http.Request, path string, q url.Values) (any, error) {
	response, err := s.options.IaCProvider.Do(r.Context(), http.MethodGet, path, q, nil)
	if err != nil {
		return nil, err
	}
	if code := portalText(response, "code"); code != "" && code != "200" && code != "0" && code != "0000" && code != "SUCCESS" {
		return nil, &releaseError{Status: 502, Message: "IaC 提供方未完成查询"}
	}
	return response["data"], nil
}

func (s *Server) readProviderIaCTemplate(r *http.Request, id, version string) (portalInput, error) {
	body, err := s.iacGet(r, "/rest/v2/template/detail", url.Values{"id": {id}, "versionid": {id + version}})
	if err != nil {
		return nil, err
	}
	record, _ := body.(map[string]any)
	content := mapField(record, "content")
	if len(content) == 0 {
		return nil, &releaseError{Status: 404, Message: "IaC 模板版本没有内容"}
	}
	return content, nil
}
