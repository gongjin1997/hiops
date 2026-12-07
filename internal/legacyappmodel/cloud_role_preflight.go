package legacyappmodel

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type cloudRolePreflight struct {
	Environment string `json:"environment"`
	AppID       string `json:"appId"`
	Enterprise  string `json:"enterprise"`
	Project     string `json:"project"`
}

func parseCloudRolePreflight(raw string) ([]cloudRolePreflight, error) {
	if raw == "" {
		return nil, nil
	}
	invalid := errors.New("云角色连接预检须登记环境、应用、企业与云项目")
	if len(raw) > 64<<10 {
		return nil, invalid
	}
	reader := json.NewDecoder(strings.NewReader(raw))
	reader.DisallowUnknownFields()
	var entries []cloudRolePreflight
	if err := reader.Decode(&entries); err != nil || entries == nil || len(entries) > 128 || reader.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	seen := map[cloudRolePreflight]bool{}
	for _, entry := range entries {
		for _, field := range []string{entry.Environment, entry.AppID, entry.Enterprise, entry.Project} {
			if !validCloudComputeID(field) {
				return nil, invalid
			}
		}
		if seen[entry] {
			return nil, invalid
		}
		seen[entry] = true
	}
	return entries, nil
}

func (s service) cloudRoleCandidate(r *http.Request, in document) (document, string, error) {
	selection := cloudRolePreflight{r.PathValue("project"), appID(r), in.string("enterprise"), in.string("project")}
	for _, entry := range s.provider.cloudRuntime.rolePreflight {
		if entry == selection {
			secret := in.string("secret")
			if secret == "" || secret == "******" || len(secret) > 8192 || strings.ContainsRune(secret, 0) {
				return nil, "", modelError("云连接预检须提供有效凭据")
			}
			return document{
				"project": selection.Project, "enterprise": selection.Enterprise, "account": in.string("account"),
			}, secret, nil
		}
	}
	return nil, "", modelError("当前环境未登记该云项目的连接预检")
}
