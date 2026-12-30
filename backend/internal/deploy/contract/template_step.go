package contract

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
)

// ValidVersion 检查模板和组合模板使用的版本号。版本号也作为路径段传递。
func ValidVersion(v string) bool {
	return v != "" && v != "." && v != ".." && strings.TrimSpace(v) == v && utf8.RuneCountInString(v) <= 64 &&
		!strings.ContainsAny(v, "/\\?#") && strings.IndexFunc(v, unicode.IsControl) < 0
}

// ScriptInput 是模板编辑、产品包和执行前校验共用的脚本配置。
type ScriptInput struct {
	ID      string            `json:"scriptId" choice:"source"`
	Content string            `json:"scriptContent" choice:"source"`
	Type    string            `json:"scriptType"`
	Digest  string            `json:"scriptDigest"`
	Name    string            `json:"scriptName"`
	User    string            `json:"execUser" required:"true"`
	Hosts   any               `json:"hosts" required:"true" field:"hosts"`
	Params  map[string]string `json:"params" field:"stringMap"`
}

// Source 核对脚本语言和内容，保留仅用登记编号或摘要选择脚本的语义。
func (in ScriptInput) Source(report func(string, string)) (typ, digest string) {
	digest = strings.ToLower(in.Digest)
	typ = agentproto.CanonicalScriptType(in.Type)
	if typ != "" && typ != "shell" && typ != "python" {
		report("scriptType", "只支持 Shell 或 Python 脚本")
	}
	if in.Content != "" {
		if strings.TrimSpace(in.Content) == "" || len(in.Content) > 64<<10 || strings.ContainsRune(in.Content, 0) {
			report("scriptContent", "脚本内容不能为空或超过 64 KiB，且不能包含空字符")
		}
		sum := agentproto.ScriptContentDigest(in.Content)
		if digest != "" && digest != sum {
			report("scriptDigest", "脚本内容与摘要不一致")
		}
		digest = sum
		if typ == "" {
			typ = "shell"
		}
	}
	return typ, digest
}

// CheckStep 校验模板及产品包的执行顺序和策略。只能依赖已经出现的步骤。
func CheckStep(seen map[string]bool, key string, dependsOn []string, p execution.StepPolicy, report func(string, string)) {
	if key != strings.TrimSpace(key) || seen[key] {
		report("key", "步骤标识不能重复或含首尾空格")
	}
	deps := map[string]bool{}
	for j, dep := range dependsOn {
		if !seen[dep] || deps[dep] {
			report(fmt.Sprintf("dependsOn[%d]", j), "请引用不重复的前序步骤")
		}
		deps[dep] = true
	}
	seen[key] = true
	if p.TimeoutSeconds > 604800 {
		report("policy.timeoutSeconds", "超时时间不能超过 604800 秒")
		p.TimeoutSeconds = 0 // 已报告模板的更严格上限。
	}
	p.CheckFields(report)
}

const paramPattern = `\$\{([A-Za-z_][A-Za-z0-9_.-]{0,127})\}`

var (
	ParamReference = regexp.MustCompile("^" + paramPattern + "$")
	EmbeddedParam  = regexp.MustCompile(paramPattern)
)

// CheckScriptParams 拒绝显式 null、非文本值和过多的参数，禁用步骤也检查。
func CheckScriptParams(cfg map[string]any, issue func(string, string)) bool {
	value, ok := cfg["params"]
	if !ok {
		return true
	}
	params, valid := value.(map[string]any)
	if !valid || len(params) > agentproto.MaxScriptParams {
		issue("params", "脚本参数须为不超过 64 项的键值对象")
		return false
	}
	for k, v := range params {
		if !agentproto.ValidScriptParamName(k) {
			issue("params", "脚本参数名无效或使用了节点保留名")
			return false
		}
		if _, ok := v.(string); !ok {
			issue("params", "脚本参数值须为文本")
			return false
		}
	}
	return true
}

// ResolveScriptValue 展开一次脚本映射。引用的值不能再注入表达式。
func ResolveScriptValue(raw string, run bool, lookup func(string) (string, string)) (string, bool, string) {
	if !strings.Contains(raw, "${") {
		if len(raw) > agentproto.MaxScriptValueBytes || strings.ContainsAny(raw, "\r\n\x00") {
			return "", true, "参数值不能换行，最多 2048 字节"
		}
		return raw, true, ""
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", false, "脚本参数仅支持引用已声明的非敏感模板参数"
	}
	var badMsg string
	resolved := EmbeddedParam.ReplaceAllStringFunc(raw, func(tok string) string {
		if badMsg != "" {
			return ""
		}
		refKey := tok[2 : len(tok)-1]
		val, msg := lookup(refKey)
		if msg != "" {
			badMsg = msg
			return ""
		}
		if !run {
			return ""
		}
		if val == "" {
			badMsg = "请为脚本引用的参数提供有效值"
			return ""
		}
		if strings.Contains(val, "${") {
			badMsg = "脚本参数值不能包含嵌套变量或表达式"
			return ""
		}
		if strings.ContainsAny(val, "\r\n\x00") {
			badMsg = "参数值不能换行，最多 2048 字节"
			return ""
		}
		return val
	})
	if badMsg != "" {
		return "", false, badMsg
	}
	if strings.Contains(resolved, "${") {
		return "", false, "脚本参数变量引用格式无效"
	}
	if !run {
		return raw, false, ""
	}
	if len(resolved) > agentproto.MaxScriptValueBytes || strings.ContainsAny(resolved, "\r\n\x00") {
		return "", false, "参数值不能换行，最多 2048 字节"
	}
	return resolved, true, ""
}
