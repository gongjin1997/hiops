package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	iacScriptOutputBindings = "scriptOutputBindings"
	maxIACScriptOutputs     = 100
)

func (s service) handleIACJobCreate() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Preserve the shared request limit, number decoding and error response.
		// Retain the raw script request so duplicate output keys cannot be hidden
		// by the map decoder's last value for each key.
		var raw bytes.Buffer
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.TeeReader(r.Body, &raw), r.Body}
		}
		s.handle(func(r *http.Request, in document) (reply, error) {
			if in.string("type") == "script" && duplicateIACScriptOutputAliases(raw.Bytes()) {
				return reply{}, modelError("IaC 脚本的输出别名或 outputs 字段重复")
			}
			return s.createIACJob(r, in)
		}).ServeHTTP(w, r)
	})
}

// The shared request decoder has already validated the top-level object.
func duplicateIACScriptOutputAliases(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	_, _ = decoder.Token()
	foundOutputs := false
	for decoder.More() {
		field, _ := decoder.Token()
		var value json.RawMessage
		_ = decoder.Decode(&value)
		if field != "outputs" {
			continue
		}
		if foundOutputs {
			return true
		}
		foundOutputs = true
		outputs := json.NewDecoder(bytes.NewReader(value))
		if token, _ := outputs.Token(); token != json.Delim('{') {
			continue
		}
		seen := map[string]bool{}
		for outputs.More() {
			alias, _ := outputs.Token()
			name := alias.(string)
			if seen[name] {
				return true
			}
			seen[name] = true
			_ = outputs.Decode(&value)
		}
	}
	return false
}

func validIACScriptOutputNames(names []string) bool {
	if len(names) > maxIACScriptOutputs {
		return false
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > 128 || !saltVariable.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func bindIACScriptOutputs(raw any, hosts, allowed []string) (map[string]document, error) {
	if raw == nil {
		return nil, nil
	}
	requested, ok := raw.(map[string]any)
	if !ok || len(requested) > maxIACScriptOutputs {
		return nil, modelError("IaC 脚本输出须为别名到主机.变量的映射")
	}
	bindings := make(map[string]document, len(hosts))
	for _, host := range hosts {
		bindings[host] = document{}
	}
	for alias, reference := range requested {
		value, ok := reference.(string)
		separator := strings.LastIndexByte(value, '.')
		if !ok || separator < 1 || len(alias) > 255 || alias == "" || alias != strings.TrimSpace(alias) ||
			strings.ContainsFunc(alias, unicode.IsControl) {
			return nil, modelError("IaC 脚本输出别名或主机.变量无效")
		}
		host, name := value[:separator], value[separator+1:]
		if bindings[host] == nil || !slices.Contains(allowed, name) {
			return nil, modelError("IaC 脚本输出须属于目标主机并且已登记")
		}
		bindings[host][alias] = name
	}
	return bindings, nil
}

func iacScriptOutputNames(bindings document) []string {
	names := make(map[string]struct{}, len(bindings))
	for _, name := range bindings {
		names[name.(string)] = struct{}{}
	}
	return slices.Sorted(maps.Keys(names))
}

// CompileIACScriptOutputs appends the deterministic output capture epilogue to
// a shell script when output variable names are requested.
func CompileIACScriptOutputs(approved, subID string, names []string) string {
	if len(names) == 0 {
		return approved
	}
	bindings := make(document, len(names))
	for _, n := range names {
		bindings[n] = n
	}
	return compileIACScriptOutputs(approved, subID, bindings)
}

// ParseIACScriptOutputs extracts framed output variables from script stdout.
func ParseIACScriptOutputs(stdout, subID string, names []string) (string, map[string]string) {
	return parseIACScriptOutputs(stdout, subID, names)
}

func compileIACScriptOutputs(approved, subID string, bindings document) string {
	if len(bindings) == 0 {
		return approved
	}
	var script strings.Builder
	script.WriteString(approved)
	// The epilogue runs only after the original script reaches its end with
	// status zero. Positional arguments retain the original values before
	// LC_ALL=C changes the length calculation from characters to bytes.
	script.WriteString("\n\ncase $? in 0) ;; *) exit ;; esac\n(\nset --")
	names := iacScriptOutputNames(bindings)
	for _, name := range names {
		script.WriteString(` "${` + name + `?LiveOps output is unset}"`)
	}
	marker := "@liveops-output:" + subID
	script.WriteString("\nexport LC_ALL=C\ncommand printf '\\n%s\\n' '" + marker + " begin' || exit $?\n")
	for _, name := range names {
		script.WriteString("command printf '%s %s\\n%s\\n' '" + name + "' \"${#1}\" \"$1\" || exit $?\nshift\n")
	}
	script.WriteString("command printf '%s\\n' '" + marker + " end'\n)\n")
	return script.String()
}

func completeIACScriptOutputs(sub, receipt document) (status, stdout string) {
	stdout = receipt.string("stdout")
	if receipt.string("retcode") != "0" {
		return "fail", stdout
	}
	raw, configured := sub[iacScriptOutputBindings]
	if !configured {
		return "success", stdout
	}
	bindings, ok := raw.(map[string]any)
	if !ok || len(bindings) == 0 || strings.EqualFold(receipt.string("cache_error"), "true") {
		return "fail", "IaC 脚本执行或输出记录无效"
	}
	for _, name := range bindings {
		if value, ok := name.(string); !ok || !saltVariable.MatchString(value) {
			return "fail", "IaC 脚本输出记录无效"
		}
	}
	stdout, values := parseIACScriptOutputs(stdout, sub.string("id"), iacScriptOutputNames(bindings))
	if values == nil {
		return "fail", stdout + "\nIaC 脚本输出缺失或格式无效"
	}
	outputs := make(document, len(bindings))
	for alias, name := range bindings {
		outputs[alias] = values[name.(string)]
	}
	sub["outputs"] = outputs
	return "success", stdout
}

func parseIACScriptOutputs(stdout, subID string, names []string) (string, map[string]string) {
	marker := "@liveops-output:" + subID
	begin := marker + " begin\n"
	// Salt can strip the first or last newline at the stdout boundary.
	log, frame, found := strings.Cut(stdout, "\n"+begin)
	if strings.HasPrefix(stdout, begin) {
		log, frame, found = "", stdout[len(begin):], true
	}
	if !found {
		return stdout, nil
	}
	values := make(map[string]string, len(names))
	for _, name := range names {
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
