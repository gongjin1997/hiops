package step

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

var (
	posixAccountPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9._-]{0,31}$`)
	posixModePattern    = regexp.MustCompile(`^[0-7]{3,4}$`)
	posixOwnerPattern   = regexp.MustCompile(`^[a-zA-Z0-9._-]+(?::[a-zA-Z0-9._-]+)?$`)
	protectedSystemDirs = map[string]bool{
		"/": true, "/bin": true, "/boot": true, "/dev": true, "/etc": true,
		"/lib": true, "/lib64": true, "/proc": true, "/root": true,
		"/run": true, "/sbin": true, "/sys": true, "/usr": true, "/var": true,
	}
)

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isExpressionOrMatch(v string, rx *regexp.Regexp) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if strings.Contains(v, "${") || runconfig.HasDeploymentFunction(v) {
		return !strings.ContainsAny(v, "\x00\r\n")
	}
	return rx.MatchString(v)
}

func BuiltinPath(p string, destructive bool) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || len(p) > 512 || strings.ContainsAny(p, "\x00\r\n") {
		return "", contract.ModelError("文件路径无效或包含非法字符")
	}
	if strings.Contains(p, "${") || runconfig.HasDeploymentFunction(p) {
		if strings.Contains(p, "..") {
			return "", contract.ModelError("文件路径禁止包含目录穿越 ..")
		}
		return p, nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", contract.ModelError("文件路径必须为绝对路径")
	}
	if strings.Contains(p, "..") {
		return "", contract.ModelError("文件路径禁止包含目录穿越 ..")
	}
	clean := path.Clean(p)
	if destructive && protectedSystemDirs[clean] {
		return "", contract.ModelError("禁止对受保护系统目录执行破坏性文件操作: " + clean)
	}
	return clean, nil
}

type builtinCompileMode int

const (
	builtinModeLegacyModel builtinCompileMode = iota
	builtinModeRegistered
	builtinModeRegisteredLegacy
)

// accountCommandLocator resolves the six controlled Linux account tools inside
// the signed Agent's restricted PATH=/usr/bin:/bin without widening PATH or
// relying on host symlinks. Missing tools fail explicitly with exit code 127.
const accountCommandLocator = `_hiops_find_account_cmd() {
  for _d in /usr/sbin /sbin /usr/bin /bin; do
    if [ -x "$_d/$1" ] && [ ! -d "$_d/$1" ]; then
      printf '%s\n' "$_d/$1"
      return 0
    fi
  done
  printf 'missing required account command: %s\n' "$1" >&2
  return 127
}`

func isBuiltinAccountStep(kind string) bool {
	switch kind {
	case "addGroup", "delGroup", "addUser", "delUser", "updateUser":
		return true
	default:
		return false
	}
}

// compileBuiltinStepToScript validates and compiles one of the 10 built-in
// user/group or file steps into a normalized modelScriptSpec document so it
// executes natively through the platform's Go Agent / Salt 3008.6 pipeline.
func CompileBuiltinStepToScript(point contract.Document) (contract.Document, []contract.ModelScriptExport, error) {
	if point["v1HostCredential"] != nil {
		return nil, nil, contract.ModelError("受保护的主机口令只允许通过原部署模板发起")
	}
	return compileBuiltin(point, builtinModeLegacyModel)
}

func compileRegisteredAction(point contract.Document, mode builtinCompileMode) (string, error) {
	if point["script"] != nil || point["scriptParams"] != nil || point["exportParams"] != nil || point.String("execUser") == "" || point["hosts"] == nil {
		return "", contract.ModelError("主机操作不能包含自定义脚本或参数")
	}
	spec, _, err := compileBuiltin(point, mode)
	if err != nil {
		return "", err
	}
	return spec.String("script"), nil
}

// CompileRegisteredAction uses the same compiler with a POSIX prologue for
// the signed Agent's /bin/sh. Built-in account steps explicitly locate their
// tools under /usr/sbin:/sbin:/usr/bin:/bin without widening Agent PATH.
func CompileRegisteredAction(point contract.Document) (string, error) {
	return compileRegisteredAction(point, builtinModeRegistered)
}

// CompileLegacyRegisteredAction compiles the pre-locator registered bytes for
// the five built-in account actions so pre-existing approved registrations can
// be matched read-only without mutating ops_scripts or relaxing verification.
// Non-account steps return an empty string (no legacy alternate).
func CompileLegacyRegisteredAction(point contract.Document) (string, error) {
	if !isBuiltinAccountStep(strings.TrimSpace(point.String("stepType"))) {
		return "", nil
	}
	return compileRegisteredAction(point, builtinModeRegisteredLegacy)
}

func compileBuiltin(point contract.Document, mode builtinCompileMode) (contract.Document, []contract.ModelScriptExport, error) {
	registered := mode != builtinModeLegacyModel
	resolveAccountCmd := mode == builtinModeRegistered
	kind := strings.TrimSpace(point.String("stepType"))
	if !contract.IsBuiltinScriptStep(kind) {
		return nil, nil, contract.ModelError("不支持的内置步骤类型: " + kind)
	}

	compiled := contract.Document{
		"stepName":   point.String("stepName"),
		"stepType":   "script",
		"scriptType": "sh",
		"execUser":   contract.DefaultString(point.String("execUser"), "root"),
	}
	if point["hosts"] != nil {
		compiled["hosts"] = point["hosts"]
	} else {
		hostInfos := strings.TrimSpace(point.String("hostInfos"))
		if hostInfos == "" {
			hostInfos = `[{"hostName":"default","ip":"default"}]`
		}
		compiled["hostInfos"] = hostInfos
	}
	if t := point.String("timeOut"); t != "" {
		compiled["timeOut"] = t
	}
	if ep := point["exportParams"]; ep != nil {
		compiled["exportParams"] = ep
	}

	var scriptParams []any
	if existing := point.Objects("scriptParams"); len(existing) > 0 {
		for _, p := range existing {
			scriptParams = append(scriptParams, map[string]any(p))
		}
	}

	var lines []string
	if registered {
		lines = append(lines, "set -eu")
	} else {
		lines = append(lines, "set -euo pipefail")
	}

	switch kind {
	case "addGroup":
		groupName := strings.TrimSpace(point.String("groupName"))
		if !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, contract.ModelError("addGroup 的 groupName 格式无效")
		}
		gid := strings.TrimSpace(point.String("gid"))
		if gid != "" && !strings.Contains(gid, "${") {
			if n, err := strconv.Atoi(gid); err != nil || n < 0 || n > 65535 {
				return nil, nil, contract.ModelError("addGroup 的 gid 须为有效整数")
			}
		}
		if custom := strings.TrimSpace(point.String("script")); custom != "" {
			lines = append(lines, custom)
		} else if resolveAccountCmd {
			lines = append(lines, accountCommandLocator)
			lines = append(lines, fmt.Sprintf("if ! getent group %s >/dev/null 2>&1; then", shellSingleQuote(groupName)))
			lines = append(lines, `  _hiops_groupadd="$(_hiops_find_account_cmd groupadd)"`)
			if gid != "" {
				lines = append(lines, fmt.Sprintf(`  "$_hiops_groupadd" -g %s %s`, shellSingleQuote(gid), shellSingleQuote(groupName)))
			} else {
				lines = append(lines, fmt.Sprintf(`  "$_hiops_groupadd" %s`, shellSingleQuote(groupName)))
			}
			lines = append(lines, "fi")
		} else if gid != "" {
			lines = append(lines, fmt.Sprintf("getent group %s >/dev/null 2>&1 || groupadd -g %s %s",
				shellSingleQuote(groupName), shellSingleQuote(gid), shellSingleQuote(groupName)))
		} else {
			lines = append(lines, fmt.Sprintf("getent group %s >/dev/null 2>&1 || groupadd %s",
				shellSingleQuote(groupName), shellSingleQuote(groupName)))
		}

	case "delGroup":
		groupName := strings.TrimSpace(point.String("groupName"))
		if !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, contract.ModelError("delGroup 的 groupName 格式无效")
		}
		if strings.EqualFold(groupName, "root") {
			return nil, nil, contract.ModelError("禁止删除 root 系统用户组")
		}
		if custom := strings.TrimSpace(point.String("script")); custom != "" {
			lines = append(lines, custom)
		} else if resolveAccountCmd {
			lines = append(lines, accountCommandLocator)
			lines = append(lines, fmt.Sprintf("if getent group %s >/dev/null 2>&1; then", shellSingleQuote(groupName)))
			lines = append(lines, `  _hiops_groupdel="$(_hiops_find_account_cmd groupdel)"`)
			lines = append(lines, fmt.Sprintf(`  "$_hiops_groupdel" %s`, shellSingleQuote(groupName)))
			lines = append(lines, "fi")
		} else {
			lines = append(lines, fmt.Sprintf("if getent group %s >/dev/null 2>&1; then groupdel %s; fi",
				shellSingleQuote(groupName), shellSingleQuote(groupName)))
		}

	case "addUser":
		userName := strings.TrimSpace(point.String("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, contract.ModelError("addUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return nil, nil, contract.ModelError("禁止通过 addUser 覆盖 root 账号")
		}
		password := point.String("password")
		if strings.TrimSpace(password) == "" {
			return nil, nil, contract.ModelError("addUser 缺少 password 参数")
		}
		groupName := strings.TrimSpace(point.String("groupName"))
		if groupName != "" && !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, contract.ModelError("addUser 的 groupName 格式无效")
		}
		homeDir := strings.TrimSpace(point.String("homeDir"))
		if homeDir != "" {
			if _, err := BuiltinPath(homeDir, false); err != nil {
				return nil, nil, err
			}
		}
		scriptParams = append(scriptParams, map[string]any{"key": "HIOPS_BUILTIN_SECRET_PASS", "value": password})
		if custom := strings.TrimSpace(point.String("script")); custom != "" {
			lines = append(lines, custom)
		} else if resolveAccountCmd {
			lines = append(lines, accountCommandLocator)
			lines = append(lines, `_hiops_chpasswd="$(_hiops_find_account_cmd chpasswd)"`)
			args := []string{`"$_hiops_useradd"`, "-m"}
			if groupName != "" {
				args = append(args, "-g", shellSingleQuote(groupName))
			}
			if homeDir != "" {
				args = append(args, "-d", shellSingleQuote(homeDir))
			}
			args = append(args, shellSingleQuote(userName))
			lines = append(lines, fmt.Sprintf("if ! id -u %s >/dev/null 2>&1; then", shellSingleQuote(userName)))
			lines = append(lines, `  _hiops_useradd="$(_hiops_find_account_cmd useradd)"`)
			lines = append(lines, "  "+strings.Join(args, " "))
			lines = append(lines, "fi")
			lines = append(lines, fmt.Sprintf(`printf '%%s:%%s\n' %s "${HIOPS_BUILTIN_SECRET_PASS}" | "$_hiops_chpasswd"`, shellSingleQuote(userName)))
		} else {
			args := []string{"useradd", "-m"}
			if groupName != "" {
				args = append(args, "-g", shellSingleQuote(groupName))
			}
			if homeDir != "" {
				args = append(args, "-d", shellSingleQuote(homeDir))
			}
			args = append(args, shellSingleQuote(userName))
			lines = append(lines, fmt.Sprintf("id -u %s >/dev/null 2>&1 || %s", shellSingleQuote(userName), strings.Join(args, " ")))
			lines = append(lines, fmt.Sprintf("printf '%%s:%%s\\n' %s \"${HIOPS_BUILTIN_SECRET_PASS}\" | chpasswd", shellSingleQuote(userName)))
		}

	case "delUser":
		userName := strings.TrimSpace(point.String("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, contract.ModelError("delUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return nil, nil, contract.ModelError("禁止删除 root 账号")
		}
		if custom := strings.TrimSpace(point.String("script")); custom != "" {
			lines = append(lines, custom)
		} else if resolveAccountCmd {
			lines = append(lines, accountCommandLocator)
			lines = append(lines, fmt.Sprintf("if id -u %s >/dev/null 2>&1; then", shellSingleQuote(userName)))
			lines = append(lines, `  _hiops_userdel="$(_hiops_find_account_cmd userdel)"`)
			lines = append(lines, fmt.Sprintf(`  "$_hiops_userdel" -r %s`, shellSingleQuote(userName)))
			lines = append(lines, "fi")
		} else {
			lines = append(lines, fmt.Sprintf("if id -u %s >/dev/null 2>&1; then userdel -r %s; fi",
				shellSingleQuote(userName), shellSingleQuote(userName)))
		}

	case "updateUser":
		userName := strings.TrimSpace(point.String("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, contract.ModelError("updateUser 的 userName 格式无效")
		}
		groupName := strings.TrimSpace(point.String("groupName"))
		if groupName != "" && !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, contract.ModelError("updateUser 的 groupName 格式无效")
		}
		password := point.String("password")
		if strings.TrimSpace(password) != "" {
			scriptParams = append(scriptParams, map[string]any{"key": "HIOPS_BUILTIN_SECRET_PASS", "value": password})
		}
		if custom := strings.TrimSpace(point.String("script")); custom != "" {
			lines = append(lines, custom)
		} else if resolveAccountCmd {
			hasPass := strings.TrimSpace(password) != ""
			if groupName == "" && !hasPass {
				lines = append(lines, fmt.Sprintf("id %s", shellSingleQuote(userName)))
			} else {
				lines = append(lines, accountCommandLocator)
				if groupName != "" {
					lines = append(lines, `_hiops_usermod="$(_hiops_find_account_cmd usermod)"`)
				}
				if hasPass {
					lines = append(lines, `_hiops_chpasswd="$(_hiops_find_account_cmd chpasswd)"`)
				}
				if groupName != "" {
					lines = append(lines, fmt.Sprintf(`"$_hiops_usermod" -g %s %s`, shellSingleQuote(groupName), shellSingleQuote(userName)))
				}
				if hasPass {
					lines = append(lines, fmt.Sprintf(`printf '%%s:%%s\n' %s "${HIOPS_BUILTIN_SECRET_PASS}" | "$_hiops_chpasswd"`, shellSingleQuote(userName)))
				}
			}
		} else {
			if groupName != "" {
				lines = append(lines, fmt.Sprintf("usermod -g %s %s", shellSingleQuote(groupName), shellSingleQuote(userName)))
			}
			if strings.TrimSpace(password) != "" {
				lines = append(lines, fmt.Sprintf("printf '%%s:%%s\\n' %s \"${HIOPS_BUILTIN_SECRET_PASS}\" | chpasswd", shellSingleQuote(userName)))
			}
			if groupName == "" && strings.TrimSpace(password) == "" {
				lines = append(lines, fmt.Sprintf("id %s", shellSingleQuote(userName)))
			}
		}

	case "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
		fileParams := point.Objects("fileParams")
		if len(fileParams) == 0 || len(fileParams) > 100 {
			return nil, nil, contract.ModelError(kind + " 必须提供 1 到 100 条 fileParams 参数")
		}
		for idx, fp := range fileParams {
			if fp == nil {
				return nil, nil, contract.ModelError(fmt.Sprintf("%s 的第 %d 条 fileParams 无效", kind, idx+1))
			}
			switch kind {
			case "copyFile":
				src, err := BuiltinPath(contract.FirstNonEmpty(fp.String("srcPath"), fp.String("sourcePath"), fp.String("filePath")), false)
				if err != nil {
					return nil, nil, err
				}
				dst, err := BuiltinPath(contract.FirstNonEmpty(fp.String("destPath"), fp.String("targetPath"), fp.String("dstPath")), false)
				if err != nil {
					return nil, nil, err
				}
				lines = append(lines, fmt.Sprintf("mkdir -p \"$(dirname %s)\" && cp -af %s %s",
					shellSingleQuote(dst), shellSingleQuote(src), shellSingleQuote(dst)))

			case "deleteFile":
				target, err := BuiltinPath(contract.FirstNonEmpty(fp.String("filePath"), fp.String("targetPath"), fp.String("destPath")), true)
				if err != nil {
					return nil, nil, err
				}
				lines = append(lines, fmt.Sprintf("rm -rf -- %s", shellSingleQuote(target)))

			case "sedProfile":
				target, err := BuiltinPath(contract.FirstNonEmpty(fp.String("filePath"), fp.String("targetPath"), fp.String("profilePath")), false)
				if err != nil {
					return nil, nil, err
				}
				oldStr := contract.FirstNonEmpty(fp.String("oldStr"), fp.String("sourceContent"), fp.String("key"))
				newStr := contract.FirstNonEmpty(fp.String("newStr"), fp.String("targetContent"), fp.String("value"))
				if registered {
					newStr = fp.String("newStr")
				}
				if oldStr == "" || strings.ContainsAny(oldStr+newStr, "\x00\r\n") {
					return nil, nil, contract.ModelError("sedProfile 缺少有效的替换内容")
				}
				lines = append(lines, fmt.Sprintf("python3 -c 'import pathlib,sys; p=pathlib.Path(sys.argv[1]); p.write_text(p.read_text(encoding=\"utf-8\").replace(sys.argv[2],sys.argv[3]),encoding=\"utf-8\")' %s %s %s",
					shellSingleQuote(target), shellSingleQuote(oldStr), shellSingleQuote(newStr)))

			case "uncompress":
				src, err := BuiltinPath(contract.FirstNonEmpty(fp.String("filePath"), fp.String("srcPath"), fp.String("sourcePath")), false)
				if err != nil {
					return nil, nil, err
				}
				dst, err := BuiltinPath(contract.FirstNonEmpty(fp.String("destPath"), fp.String("targetPath"), fp.String("uncompressDir")), false)
				if err != nil {
					return nil, nil, err
				}
				// In a registered operation, reject links and special entries before
				// extraction. Checking realpath alone misses links created by the archive.
				if registered {
					lines = append(lines, fmt.Sprintf("mkdir -p %s && python3 -I -c %s %s %s", shellSingleQuote(dst), shellSingleQuote(extractRegularFiles), shellSingleQuote(src), shellSingleQuote(dst)))
					continue
				}
				// Safe extraction with traversal guard (ZipSlip / tar path-escape protection)
				lines = append(lines, fmt.Sprintf("mkdir -p %s && python3 -c 'import os,sys,tarfile,zipfile; src,dst=sys.argv[1],os.path.realpath(sys.argv[2])\nif zipfile.is_zipfile(src):\n with zipfile.ZipFile(src) as z:\n  for m in z.namelist():\n   t=os.path.realpath(os.path.join(dst,m))\n   if not (t==dst or t.startswith(dst+os.sep)): raise SystemExit(\"unsafe zip path\")\n  z.extractall(dst)\nelse:\n with tarfile.open(src) as tf:\n  for m in tf.getmembers():\n   t=os.path.realpath(os.path.join(dst,m.name))\n   if not (t==dst or t.startswith(dst+os.sep)): raise SystemExit(\"unsafe tar path\")\n  tf.extractall(dst)' %s %s",
					shellSingleQuote(dst), shellSingleQuote(src), shellSingleQuote(dst)))

			case "updatePermissions":
				target, err := BuiltinPath(contract.FirstNonEmpty(fp.String("filePath"), fp.String("targetPath"), fp.String("destPath")), false)
				if err != nil {
					return nil, nil, err
				}
				mode := strings.TrimSpace(contract.FirstNonEmpty(fp.String("mode"), fp.String("permissions"), fp.String("authority")))
				owner := strings.TrimSpace(contract.FirstNonEmpty(fp.String("owner"), fp.String("user")))
				group := strings.TrimSpace(fp.String("group"))
				if owner != "" && group != "" && !strings.Contains(owner, ":") {
					owner = owner + ":" + group
				}
				if mode == "" && owner == "" {
					return nil, nil, contract.ModelError("updatePermissions 至少需要提供 mode 或 owner")
				}
				if mode != "" {
					if !isExpressionOrMatch(mode, posixModePattern) {
						return nil, nil, contract.ModelError("updatePermissions 的 mode 须为 3-4 位八进制权限")
					}
					lines = append(lines, fmt.Sprintf("chmod %s %s", shellSingleQuote(mode), shellSingleQuote(target)))
				}
				if owner != "" {
					if !isExpressionOrMatch(owner, posixOwnerPattern) {
						return nil, nil, contract.ModelError("updatePermissions 的 owner 格式无效")
					}
					lines = append(lines, fmt.Sprintf("chown %s %s", shellSingleQuote(owner), shellSingleQuote(target)))
				}
			}
		}
	}

	compiled["script"] = strings.Join(lines, "\n")
	if len(scriptParams) > 0 {
		compiled["scriptParams"] = scriptParams
	}
	spec, exports, err := ModelScriptSpec(compiled)
	if err != nil {
		return nil, nil, err
	}
	spec["builtinStepType"] = kind
	return spec, exports, nil
}

const extractRegularFiles = `import os,sys,tarfile,zipfile,stat
src,dst=sys.argv[1],os.path.realpath(sys.argv[2])
def check(name):
 if os.path.isabs(name) or ".." in name.split("/") or os.path.commonpath([dst,os.path.realpath(os.path.join(dst,name))])!=dst:
  raise SystemExit("unsafe archive path")
if zipfile.is_zipfile(src):
 with zipfile.ZipFile(src) as z:
  for m in z.infolist():
   check(m.filename)
   if stat.S_ISLNK(m.external_attr>>16): raise SystemExit("unsafe zip entry")
  z.extractall(dst)
else:
 with tarfile.open(src) as tf:
  for m in tf.getmembers():
   check(m.name)
   if not (m.isfile() or m.isdir()): raise SystemExit("unsafe tar entry")
  tf.extractall(dst)`

func IsRemoteSendAPIStep(point contract.Document) bool {
	return point != nil &&
		point.String("stepType") == "sendAPI" &&
		strings.EqualFold(strings.TrimSpace(point.String("execMachine")), "remote")
}

// compileRemoteSendAPIToScript compiles a sendAPI step with execMachine=remote
// into a controlled POSIX curl script executed on managed target hosts via
// Go Agent or Salt 3008.6 (model_script.go), preserving method/headers/body/status check.
func CompileRemoteSendAPIToScript(point contract.Document) (contract.Document, []contract.ModelScriptExport, error) {
	apiURL := strings.TrimSpace(point.String("apiUrl"))
	if apiURL == "" || len(apiURL) > 2048 || strings.ContainsAny(apiURL, "\x00\r\n") {
		return nil, nil, contract.ModelError("远程 sendAPI 步骤缺少有效 apiUrl")
	}
	if !strings.Contains(apiURL, "${") && !runconfig.HasDeploymentFunction(apiURL) {
		lower := strings.ToLower(apiURL)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return nil, nil, contract.ModelError("远程 sendAPI 仅允许 http/https 协议")
		}
	}
	method := strings.ToUpper(strings.TrimSpace(point.String("apiType")))
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
	default:
		return nil, nil, contract.ModelError("远程 sendAPI 的 apiType 无效")
	}
	successCode := strings.TrimSpace(point.String("successCode"))
	if successCode == "" {
		successCode = "200"
	}
	if _, err := strconv.Atoi(successCode); err != nil {
		return nil, nil, contract.ModelError("远程 sendAPI 的 successCode 须为 HTTP 状态码整数")
	}

	var curlArgs []string
	curlArgs = append(curlArgs, "curl", "-sS", "--max-time", "30", "-X", shellSingleQuote(method))
	for _, h := range point.Objects("headerList") {
		k := strings.TrimSpace(h.String("key"))
		v := h.String("value")
		if k == "" || strings.ContainsAny(k+v, "\x00\r\n:") {
			continue
		}
		curlArgs = append(curlArgs, "-H", shellSingleQuote(k+": "+v))
	}
	body := point.String("body")
	if body != "" {
		if len(body) > 16384 || strings.ContainsRune(body, '\x00') {
			return nil, nil, contract.ModelError("远程 sendAPI 请求体超出限制")
		}
		curlArgs = append(curlArgs, "-H", "'Content-Type: application/json'", "--data-raw", shellSingleQuote(body))
	}
	curlArgs = append(curlArgs, "-w", `'\n%{http_code}'`, shellSingleQuote(apiURL))

	script := strings.Join([]string{
		"set -euo pipefail",
		"RESP=$(" + strings.Join(curlArgs, " ") + ")",
		`CODE=$(printf '%s\n' "$RESP" | tail -n 1)`,
		`BODY=$(printf '%s\n' "$RESP" | sed '$d')`,
		`printf '%s\n' "$BODY"`,
		fmt.Sprintf(`test "$CODE" = %s || { echo "remote sendAPI expected %s got $CODE" >&2; exit 1; }`, shellSingleQuote(successCode), successCode),
	}, "\n")

	compiled := contract.Document{
		"stepName":   point.String("stepName"),
		"stepType":   "script",
		"scriptType": "sh",
		"execUser":   contract.DefaultString(point.String("execUser"), "root"),
		"script":     script,
	}
	if point["hosts"] != nil {
		compiled["hosts"] = point["hosts"]
	} else {
		hostInfos := strings.TrimSpace(point.String("hostInfos"))
		if hostInfos == "" {
			hostInfos = `[{"hostName":"default","ip":"default"}]`
		}
		compiled["hostInfos"] = hostInfos
	}
	if t := point.String("timeOut"); t != "" {
		compiled["timeOut"] = t
	}
	spec, exports, err := ModelScriptSpec(compiled)
	if err != nil {
		return nil, nil, err
	}
	spec["builtinStepType"] = "sendAPI:remote"
	return spec, exports, nil
}
