// Package hoststep declares the concrete host actions shared by the editor,
// deployment planner and kernel. A plan references an approved digest. It
// cannot carry source code, arbitrary script arguments or a clear password.
package hoststep

import (
	"encoding/json"
	"errors"
	"hiops/internal/agentproto"
	"strings"
)

type Field struct {
	Key               string  `json:"key"`
	Type              string  `json:"type"`
	Required          bool    `json:"required"`
	Fields            []Field `json:"fields,omitempty"`
	UnavailableReason string  `json:"unavailableReason,omitempty"`
}

type Action struct {
	Type, Name string
	Fields     []Field
}

func text(key string, required bool) Field {
	return Field{Key: key, Type: "string", Required: required}
}
func file(kind, name string, row ...Field) Action {
	return action(kind, name, Field{Key: "fileParams", Type: "array", Required: true, Fields: row})
}
func action(kind, name string, extra ...Field) Action {
	return Action{kind, name, append([]Field{{Key: "hosts", Type: "hosts", Required: true}, text("execUser", true)}, extra...)}
}

var actions = []Action{
	file("copyFile", "复制文件", text("srcPath", true), text("destPath", true)),
	file("deleteFile", "删除文件", text("filePath", true)),
	file("sedProfile", "文本替换", text("filePath", true), text("oldStr", true), text("newStr", true)),
	file("uncompress", "解压", text("filePath", true), text("destPath", true)),
	file("updatePermissions", "修改权限", text("filePath", true), text("mode", false), text("owner", false)),
	action("addGroup", "创建用户组", text("groupName", true), text("gid", false)),
	action("delGroup", "删除用户组", text("groupName", true)),
	action("addUser", "创建用户", text("userName", true), Field{Key: "password", Type: "password", Required: true}, text("groupName", false)),
	action("delUser", "删除用户", text("userName", true)),
	action("updateUser", "修改用户", text("userName", true), text("groupName", false), Field{Key: "password", Type: "password"}),
}

// Definitions are immutable. Consumers copy fields before adding availability.
func Definitions() []Action { return actions }
func Fields(kind string) []Field {
	for _, a := range actions {
		if a.Type == kind {
			return a.Fields
		}
	}
	return nil
}

const MissingKey = "未配置凭据密钥，不能填写或使用口令"

type Plan struct {
	Env, Actor, TokenID, Confirm, Step, Kind                     string
	Template, Version, TemplateRevision, Member, CredentialOwner string
	Hosts                                                        []string `json:"hosts"`
	Nodes                                                        map[string]string
	ScriptID, Digest, User, RuleDigest                           string
	Revision                                                     int64
	Timeout                                                      int
	Password                                                     []byte `json:"sealed,omitempty"`
}

var ErrPlan = errors.New("主机操作仅接受部署模板预检后的登记和目标")

func Read(raw json.RawMessage, kind string) (Plan, error) {
	var p Plan
	if json.Unmarshal(raw, &p) != nil || p.Kind != kind || Fields(kind) == nil || p.Env == "" || p.Actor == "" || p.Step == "" ||
		p.Template == "" || p.Version == "" || p.TemplateRevision == "" || p.RuleDigest == "" || p.ScriptID == "" || len(p.Digest) != 64 || p.User == "" || p.Timeout <= 0 || p.Timeout > agentproto.MaxOperationTimeoutSeconds ||
		len(p.Hosts) == 0 || len(p.Hosts) > 100 || len(p.Nodes) != len(p.Hosts) ||
		(kind == "addUser" && len(p.Password) == 0) || (kind != "addUser" && kind != "updateUser" && len(p.Password) > 0) {
		return Plan{}, ErrPlan
	}
	seen := map[string]bool{}
	for _, h := range p.Hosts {
		if h == "" || strings.TrimSpace(h) != h || strings.Contains(h, ",") || p.Nodes[h] == "" || seen[p.Nodes[h]] {
			return Plan{}, ErrPlan
		}
		seen[p.Nodes[h]] = true
	}
	return p, nil
}
