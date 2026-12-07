package legacyappmodel

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"liveops/internal/nodeoperation"
)

const scriptOutputMarker = "@liveops-output:"

// IACScriptRule authorizes the digest of a registered script operation.
// The node independently registers the same file, identity and outputs.
type IACScriptRule struct {
	Environment string   `json:"environment"`
	App         string   `json:"appId"`
	User        string   `json:"execUser"`
	Type        string   `json:"scriptType"`
	Digest      string   `json:"sha256"`
	Outputs     []string `json:"outputs,omitempty"`
}

type IACScriptRegistry map[string]IACScriptRule

func nativeIACScriptKey(env, app, user, digest string) string {
	return resourceNetworkID("iac-agent-script", env, app, user, digest)
}

func (rule IACScriptRule) fingerprint() string {
	return resourceNetworkID(nativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest), rule.Type, iacScriptRegistrationOutputs(rule.Outputs))
}

func (rules IACScriptRegistry) Admits(env, app, user, digest, binding string, names []string) bool {
	rule, ok := rules[nativeIACScriptKey(env, app, user, digest)]
	if !ok || rule.fingerprint() != binding {
		return false
	}
	for _, name := range names {
		if !slices.Contains(rule.Outputs, name) {
			return false
		}
	}
	return true
}

func ParseIACScriptRegistry(raw string) (IACScriptRegistry, error) {
	rules := IACScriptRegistry{}
	if raw == "" {
		return rules, nil
	}
	bad := errors.New("脚本登记的环境、应用、账号、类型、摘要或输出变量无效")
	if len(raw) > 1<<20 {
		return nil, bad
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	var entries []IACScriptRule
	if err := d.Decode(&entries); err != nil || entries == nil || len(entries) > 256 || d.Decode(new(any)) != io.EOF {
		return nil, bad
	}
	for _, rule := range entries {
		digest, err := hex.DecodeString(rule.Digest)
		if err != nil || len(digest) != 32 || strings.ToLower(rule.Digest) != rule.Digest || !validCloudComputeID(rule.Environment) || !validCloudComputeID(rule.App) || !iacFileUser.MatchString(rule.User) || (rule.Type != "sh" && rule.Type != "shell") || !nodeoperation.ValidIACScriptNames(rule.Outputs) {
			return nil, bad
		}
		key := nativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest)
		if _, exists := rules[key]; exists {
			return nil, bad
		}
		slices.Sort(rule.Outputs)
		rules[key] = rule
	}
	return rules, nil
}

type IACScriptRejection string

func (e IACScriptRejection) Error() string { return string(e) }

// CompileIACScriptOutputs appends the deterministic output capture epilogue to
// a shell script when output variable names are requested.
func CompileIACScriptOutputs(approved, subID string, names []string) string {
	if len(names) == 0 {
		return approved
	}
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	var script strings.Builder
	script.WriteString(approved)
	script.WriteString("\n\ncase $? in 0) ;; *) exit ;; esac\n(\nset --")
	for _, name := range ordered {
		script.WriteString(` "${` + name + `?output is unset}"`)
	}
	marker := scriptOutputMarker + subID
	script.WriteString("\nexport LC_ALL=C\ncommand printf '\\n%s\\n' '" + marker + " begin' || exit $?\n")
	for _, name := range ordered {
		script.WriteString("command printf '%s %s\\n%s\\n' '" + name + "' \"${#1}\" \"$1\" || exit $?\nshift\n")
	}
	script.WriteString("command printf '%s\\n' '" + marker + " end'\n)\n")
	return script.String()
}

// ParseIACScriptOutputs extracts framed output variables from script stdout.
func ParseIACScriptOutputs(stdout, subID string, names []string) (string, map[string]string) {
	marker := scriptOutputMarker + subID
	begin := marker + " begin\n"
	log, frame, found := strings.Cut(stdout, "\n"+begin)
	if strings.HasPrefix(stdout, begin) {
		log, frame, found = "", stdout[len(begin):], true
	}
	if !found {
		return stdout, nil
	}
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	values := make(map[string]string, len(ordered))
	for _, name := range ordered {
		header, rest, terminated := strings.Cut(frame, "\n")
		lengthText, matched := strings.CutPrefix(header, name+" ")
		length, err := strconv.Atoi(lengthText)
		if !terminated || !matched || err != nil || length < 0 || length >= len(rest) ||
			strconv.Itoa(length) != lengthText || rest[length] != '\n' {
			return log, nil
		}
		value := rest[:length]
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return log, nil
		}
		values[name], frame = value, rest[length+1:]
	}
	if strings.TrimSuffix(frame, "\n") != marker+" end" {
		return log, nil
	}
	return log, values
}
