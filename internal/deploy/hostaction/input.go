// Package hostaction prepares and verifies registered host operations for
// deployment templates. The legacy model compiler remains the source of the
// command and parameter contract. No client script or extra arguments enter it.
package hostaction

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/step"
	"hiops/internal/execution/hoststep"
)

type Issue func(field, message string)
type Resolve func(key string) (value string, ok bool)

var (
	name     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,31}$`)
	gid      = regexp.MustCompile(`^[0-9]{1,5}$`)
	mode     = regexp.MustCompile(`^[0-7]{3,4}$`)
	variable = regexp.MustCompile(`\$\{([^{}$]+)\}`)
)

func validName(s string) bool { return name.MatchString(s) && !strings.EqualFold(s, "root") }

// A path is resolved once, before quoting. Reject nested/default/function
// expressions and apply the compiler's directory guard to the resolved path.
func pathValue(s string, write bool, resolve Resolve) (string, bool) {
	if len(s) > 512 || strings.Contains(s, "..") || strings.TrimSpace(s) != s || strings.IndexFunc(s, unicode.IsControl) >= 0 || runconfig.HasDeploymentFunction(s) {
		return "", false
	}
	ok := true
	value := variable.ReplaceAllStringFunc(s, func(token string) string {
		v, found := resolve(token[2 : len(token)-1])
		if !found || v == "" {
			ok = false
		}
		return v
	})
	if !ok || strings.ContainsAny(value, "$\\") || strings.TrimSpace(value) != value || strings.IndexFunc(value, unicode.IsControl) >= 0 || runconfig.HasDeploymentFunction(value) {
		return "", false
	}
	clean, err := step.BuiltinPath(value, write)
	return clean, err == nil
}

func checkKeys(cfg map[string]any, fields []hoststep.Field, prefix string, issue Issue) {
	for k := range cfg {
		found := false
		for _, f := range fields {
			if k == f.Key {
				found = true
				break
			}
		}
		if !found {
			issue(prefix+fields[0].Key, "该步骤含未声明的配置，请移除扩展命令、凭据或其他无关属性")
			break
		}
	}
	for _, f := range fields {
		v, exists := cfg[f.Key]
		if !exists && !f.Required {
			continue
		}
		if f.Type == "array" || f.Type == "hosts" {
			continue
		}
		text, ok := v.(string)
		if !ok || (strings.TrimSpace(text) == "" && f.Required && f.Key != "newStr") || strings.ContainsAny(text, "\r\n\x00") {
			issue(prefix+f.Key, "须为有效的单行文本")
		}
	}
}

// Normalize only the old compiler's documented spellings. An alias collision
// is an error even when two values happen to be equal.
func Normalize(kind string, cfg map[string]any, issue Issue) {
	if n, ok := cfg["gid"].(json.Number); ok {
		cfg["gid"] = n.String()
	}
	rows, _ := cfg["fileParams"].([]any)
	for i, v := range rows {
		row, _ := v.(map[string]any)
		alias := func(to string, keys ...string) {
			for _, k := range keys {
				val, ok := row[k]
				if !ok {
					continue
				}
				if _, dup := row[to]; dup {
					issue(fmt.Sprintf("fileParams[%d].%s", i, k), "请勿重复指定同一属性")
					continue
				}
				row[to] = val
				delete(row, k)
			}
		}
		switch kind {
		case "copyFile":
			alias("srcPath", "sourcePath", "filePath")
			alias("destPath", "targetPath", "dstPath")
		case "deleteFile":
			alias("filePath", "targetPath", "destPath")
		case "sedProfile":
			alias("filePath", "targetPath", "profilePath")
			alias("oldStr", "sourceContent", "key")
			alias("newStr", "targetContent", "value")
		case "uncompress":
			alias("filePath", "srcPath", "sourcePath")
			alias("destPath", "targetPath", "uncompressDir")
		case "updatePermissions":
			alias("filePath", "targetPath", "destPath")
			alias("mode", "permissions", "authority")
			alias("owner", "user")
			if g, ok := row["group"].(string); ok {
				if own, ok := row["owner"].(string); ok && own != "" && g != "" && !strings.Contains(own, ":") {
					row["owner"] = own + ":" + g
					delete(row, "group")
				}
			}
		}
	}
}

// Input checks the same field list returned by step-types. The caller supplies
// only a presence bit for a previously protected password.
func Input(kind string, cfg map[string]any, hasSecret bool, resolve Resolve, issue Issue) contract.Document {
	fields := hoststep.Fields(kind)
	if len(fields) == 0 {
		issue("hosts", "不支持的主机步骤")
		return nil
	}
	data := maps.Clone(cfg)
	if data == nil {
		data = map[string]any{}
	}
	if hasSecret {
		data["password"] = "provided"
	}
	checkKeys(data, fields, "", issue)
	value := func(k string) string { s, _ := data[k].(string); return s }
	if !name.MatchString(value("execUser")) {
		issue("execUser", "请显式选择已登记的执行账号")
	}
	for _, k := range []string{"groupName", "userName"} {
		if s := value(k); s != "" && !validName(s) {
			issue(k, "名称须符合 POSIX 规则，限 32 字，禁止 root")
		}
	}
	if s := value("gid"); s != "" {
		n, err := strconv.Atoi(s)
		if !gid.MatchString(s) || err != nil || n < 1 || n > 65535 {
			issue("gid", "GID 须为 1 至 65535 的十进制文本")
		}
	}
	if p, exists := data["password"]; exists {
		pass, _ := p.(string)
		if !ValidPassword(pass) {
			issue("password", "请填写有效口令，不能含换行、冒号、掩码或超过 2048 字节")
		}
		// Only the presence of this argument affects compilation.
		data["password"] = "provided"
	}
	if kind == "updateUser" && value("groupName") == "" && value("password") == "" {
		issue("groupName", "请设置所属组或新口令")
	}
	if fields[2].Type == "array" {
		rows, ok := data["fileParams"].([]any)
		if !ok || len(rows) < 1 || len(rows) > 100 {
			issue("fileParams", "请提供 1 至 100 行文件参数")
			return nil
		}
		resolved := make([]any, 0, len(rows))
		for i, row := range rows {
			prefix := fmt.Sprintf("fileParams[%d].", i)
			m, ok := row.(map[string]any)
			if !ok || m == nil {
				issue(fmt.Sprintf("fileParams[%d]", i), "文件参数须为对象")
				continue
			}
			checkKeys(m, fields[2].Fields, prefix, issue)
			fp := maps.Clone(m)
			for _, f := range fields[2].Fields {
				k := f.Key
				s, _ := m[k].(string)
				switch k {
				case "filePath", "destPath", "srcPath":
					p, ok := pathValue(s, k != "srcPath" && !(kind == "uncompress" && k == "filePath"), resolve)
					if !ok {
						issue(prefix+k, "请使用有效绝对路径或已声明变量，禁止目录穿越、超过 512 字节或直接写系统目录")
					}
					fp[k] = p
				case "mode":
					if s != "" && !mode.MatchString(s) {
						issue(prefix+k, "权限须为 3 至 4 位八进制文本")
					}
				case "owner":
					if s != "" {
						user, group, both := strings.Cut(s, ":")
						if !validName(user) || both && !validName(group) {
							issue(prefix+k, "属主须为有效的用户名或 用户名:组名")
						}
					}
				case "oldStr", "newStr":
					if len(s) > 64<<10 || strings.Contains(s, "${") || runconfig.HasDeploymentFunction(s) {
						issue(prefix+k, "替换内容须为有界单行原文，不能包含未解析变量")
					}
				}
			}
			if kind == "updatePermissions" {
				m, _ := fp["mode"].(string)
				o, _ := fp["owner"].(string)
				if m == "" && o == "" {
					issue(prefix+"mode", "权限与属主至少填写一项")
				}
			}
			resolved = append(resolved, fp)
		}
		data["fileParams"] = resolved
	}
	data["stepType"] = kind
	return contract.Document(data)
}

func ValidPassword(s string) bool {
	return len(s) <= 2048 && strings.TrimSpace(s) != "" && !strings.ContainsAny(s, ":\x00\r\n") && strings.Trim(s, "*•●") != "" && !strings.Contains(s, "${") && !runconfig.HasDeploymentFunction(s)
}

// Public filters old custom scripts, raw credentials and unsupported extensions
// even for a disabled step. Never serialize a nested old host document.
func Public(kind string, cfg map[string]any, sealed bool) map[string]any {
	out := map[string]any{}
	for _, f := range hoststep.Fields(kind) {
		v, ok := cfg[f.Key]
		if !ok {
			continue
		}
		switch f.Type {
		case "password":
		case "hosts":
			if names, present, ok := contract.FormatHostParamValue(v); ok && present {
				if strings.Contains(names, "${") {
					out[f.Key] = names
				} else {
					out[f.Key] = strings.Split(names, ",")
				}
			}
		case "array":
			rows, _ := v.([]any)
			list := make([]any, 0, len(rows))
			for _, x := range rows {
				src, _ := x.(map[string]any)
				dst := map[string]string{}
				for _, col := range f.Fields {
					if s, ok := src[col.Key].(string); ok {
						dst[col.Key] = s
					}
				}
				list = append(list, dst)
			}
			out[f.Key] = list
		default:
			if s, ok := v.(string); ok {
				out[f.Key] = s
			}
		}
	}
	if sealed {
		out["passwordSet"] = true
	}
	return out
}
