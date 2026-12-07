package legacyappmodel

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"liveops/internal/legacyobject"
)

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

// isBuiltinScriptStep reports whether kind is one of the 10 built-in
// ScriptSteps (addGroup/delGroup/addUser/delUser/updateUser) or
// FileSteps (copyFile/deleteFile/sedProfile/uncompress/updatePermissions).
func isBuiltinScriptStep(kind string) bool {
	switch kind {
	case "addGroup", "delGroup", "addUser", "delUser", "updateUser",
		"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
		return true
	}
	return false
}

func isBuiltinScriptStepLower(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "addgroup", "delgroup", "adduser", "deluser", "updateuser",
		"copyfile", "deletefile", "sedprofile", "uncompress", "updatepermissions":
		return true
	}
	return false
}

// decryptDeploymentSecret unwraps optional ENC(...) syntax and decrypts
// AESGCM-prefixed values using the installation configWorkKey. Plain values
// pass through unchanged.
func decryptDeploymentSecret(raw, workKey string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if strings.HasPrefix(v, "ENC(") && strings.HasSuffix(v, ")") {
		v = strings.TrimSpace(v[4 : len(v)-1])
	}
	if strings.HasPrefix(v, legacyobject.AESValuePrefix) || strings.HasPrefix(v, legacyobject.SM4ValuePrefix) {
		if strings.TrimSpace(workKey) == "" {
			return "", modelError("配置工作密钥未配置，无法解密密文凭据")
		}
		plain, err := legacyobject.DecryptValue(v, []byte(workKey))
		if err != nil {
			return "", modelError("密文凭据解密失败")
		}
		return plain, nil
	}
	return raw, nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isExpressionOrMatch(v string, rx *regexp.Regexp) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if strings.Contains(v, "${") || hasDeploymentFunction(v) {
		return !strings.ContainsAny(v, "\x00\r\n")
	}
	return rx.MatchString(v)
}

func validateBuiltinPath(p string, destructive bool) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || len(p) > 512 || strings.ContainsAny(p, "\x00\r\n") {
		return "", modelError("文件路径无效或包含非法字符")
	}
	if strings.Contains(p, "${") || hasDeploymentFunction(p) {
		if strings.Contains(p, "..") {
			return "", modelError("文件路径禁止包含目录穿越 ..")
		}
		return p, nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", modelError("文件路径必须为绝对路径")
	}
	if strings.Contains(p, "..") {
		return "", modelError("文件路径禁止包含目录穿越 ..")
	}
	clean := path.Clean(p)
	if destructive && protectedSystemDirs[clean] {
		return "", modelError("禁止对受保护系统目录执行破坏性文件操作: " + clean)
	}
	return clean, nil
}

// compileBuiltinStepToScript validates and compiles one of the 10 built-in
// user/group or file steps into a normalized modelScriptSpec document so it
// executes natively through the platform's Go Agent / Salt 3008.6 pipeline.
func compileBuiltinStepToScript(point document) (document, []modelScriptExport, error) {
	kind := strings.TrimSpace(point.string("stepType"))
	if !isBuiltinScriptStep(kind) {
		return nil, nil, modelError("不支持的内置步骤类型: " + kind)
	}

	compiled := document{
		"stepName":   point.string("stepName"),
		"stepType":   "script",
		"scriptType": "sh",
		"execUser":   defaultString(point.string("execUser"), "root"),
	}
	if point["hosts"] != nil {
		compiled["hosts"] = point["hosts"]
	} else {
		hostInfos := strings.TrimSpace(point.string("hostInfos"))
		if hostInfos == "" {
			hostInfos = `[{"hostName":"default","ip":"default"}]`
		}
		compiled["hostInfos"] = hostInfos
	}
	if t := point.string("timeOut"); t != "" {
		compiled["timeOut"] = t
	}
	if ep := point["exportParams"]; ep != nil {
		compiled["exportParams"] = ep
	}

	var scriptParams []any
	if existing := point.objects("scriptParams"); len(existing) > 0 {
		for _, p := range existing {
			scriptParams = append(scriptParams, map[string]any(p))
		}
	}

	var lines []string
	lines = append(lines, "set -euo pipefail")

	switch kind {
	case "addGroup":
		groupName := strings.TrimSpace(point.string("groupName"))
		if !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, modelError("addGroup 的 groupName 格式无效")
		}
		gid := strings.TrimSpace(point.string("gid"))
		if gid != "" && !strings.Contains(gid, "${") {
			if n, err := strconv.Atoi(gid); err != nil || n < 0 || n > 65535 {
				return nil, nil, modelError("addGroup 的 gid 须为有效整数")
			}
		}
		if custom := strings.TrimSpace(point.string("script")); custom != "" {
			lines = append(lines, custom)
		} else if gid != "" {
			lines = append(lines, fmt.Sprintf("getent group %s >/dev/null 2>&1 || groupadd -g %s %s",
				shellSingleQuote(groupName), shellSingleQuote(gid), shellSingleQuote(groupName)))
		} else {
			lines = append(lines, fmt.Sprintf("getent group %s >/dev/null 2>&1 || groupadd %s",
				shellSingleQuote(groupName), shellSingleQuote(groupName)))
		}

	case "delGroup":
		groupName := strings.TrimSpace(point.string("groupName"))
		if !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, modelError("delGroup 的 groupName 格式无效")
		}
		if strings.EqualFold(groupName, "root") {
			return nil, nil, modelError("禁止删除 root 系统用户组")
		}
		if custom := strings.TrimSpace(point.string("script")); custom != "" {
			lines = append(lines, custom)
		} else {
			lines = append(lines, fmt.Sprintf("if getent group %s >/dev/null 2>&1; then groupdel %s; fi",
				shellSingleQuote(groupName), shellSingleQuote(groupName)))
		}

	case "addUser":
		userName := strings.TrimSpace(point.string("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, modelError("addUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return nil, nil, modelError("禁止通过 addUser 覆盖 root 账号")
		}
		password := point.string("password")
		if strings.TrimSpace(password) == "" {
			return nil, nil, modelError("addUser 缺少 password 参数")
		}
		groupName := strings.TrimSpace(point.string("groupName"))
		if groupName != "" && !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, modelError("addUser 的 groupName 格式无效")
		}
		homeDir := strings.TrimSpace(point.string("homeDir"))
		if homeDir != "" {
			if _, err := validateBuiltinPath(homeDir, false); err != nil {
				return nil, nil, err
			}
		}
		scriptParams = append(scriptParams, map[string]any{"key": "LIVEOPS_BUILTIN_SECRET_PASS", "value": password})
		if custom := strings.TrimSpace(point.string("script")); custom != "" {
			lines = append(lines, custom)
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
			lines = append(lines, fmt.Sprintf("printf '%%s:%%s\\n' %s \"${LIVEOPS_BUILTIN_SECRET_PASS}\" | chpasswd", shellSingleQuote(userName)))
		}

	case "delUser":
		userName := strings.TrimSpace(point.string("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, modelError("delUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return nil, nil, modelError("禁止删除 root 账号")
		}
		if custom := strings.TrimSpace(point.string("script")); custom != "" {
			lines = append(lines, custom)
		} else {
			lines = append(lines, fmt.Sprintf("if id -u %s >/dev/null 2>&1; then userdel -r %s; fi",
				shellSingleQuote(userName), shellSingleQuote(userName)))
		}

	case "updateUser":
		userName := strings.TrimSpace(point.string("userName"))
		if !isExpressionOrMatch(userName, posixAccountPattern) {
			return nil, nil, modelError("updateUser 的 userName 格式无效")
		}
		groupName := strings.TrimSpace(point.string("groupName"))
		if groupName != "" && !isExpressionOrMatch(groupName, posixAccountPattern) {
			return nil, nil, modelError("updateUser 的 groupName 格式无效")
		}
		password := point.string("password")
		if strings.TrimSpace(password) != "" {
			scriptParams = append(scriptParams, map[string]any{"key": "LIVEOPS_BUILTIN_SECRET_PASS", "value": password})
		}
		if custom := strings.TrimSpace(point.string("script")); custom != "" {
			lines = append(lines, custom)
		} else {
			if groupName != "" {
				lines = append(lines, fmt.Sprintf("usermod -g %s %s", shellSingleQuote(groupName), shellSingleQuote(userName)))
			}
			if strings.TrimSpace(password) != "" {
				lines = append(lines, fmt.Sprintf("printf '%%s:%%s\\n' %s \"${LIVEOPS_BUILTIN_SECRET_PASS}\" | chpasswd", shellSingleQuote(userName)))
			}
			if groupName == "" && strings.TrimSpace(password) == "" {
				lines = append(lines, fmt.Sprintf("id %s", shellSingleQuote(userName)))
			}
		}

	case "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
		fileParams := point.objects("fileParams")
		if len(fileParams) == 0 || len(fileParams) > 100 {
			return nil, nil, modelError(kind + " 必须提供 1 到 100 条 fileParams 参数")
		}
		for idx, fp := range fileParams {
			if fp == nil {
				return nil, nil, modelError(fmt.Sprintf("%s 的第 %d 条 fileParams 无效", kind, idx+1))
			}
			switch kind {
			case "copyFile":
				src, err := validateBuiltinPath(firstNonEmpty(fp.string("srcPath"), fp.string("sourcePath"), fp.string("filePath")), false)
				if err != nil {
					return nil, nil, err
				}
				dst, err := validateBuiltinPath(firstNonEmpty(fp.string("destPath"), fp.string("targetPath"), fp.string("dstPath")), false)
				if err != nil {
					return nil, nil, err
				}
				lines = append(lines, fmt.Sprintf("mkdir -p \"$(dirname %s)\" && cp -af %s %s",
					shellSingleQuote(dst), shellSingleQuote(src), shellSingleQuote(dst)))

			case "deleteFile":
				target, err := validateBuiltinPath(firstNonEmpty(fp.string("filePath"), fp.string("targetPath"), fp.string("destPath")), true)
				if err != nil {
					return nil, nil, err
				}
				lines = append(lines, fmt.Sprintf("rm -rf -- %s", shellSingleQuote(target)))

			case "sedProfile":
				target, err := validateBuiltinPath(firstNonEmpty(fp.string("filePath"), fp.string("targetPath"), fp.string("profilePath")), false)
				if err != nil {
					return nil, nil, err
				}
				oldStr := firstNonEmpty(fp.string("oldStr"), fp.string("sourceContent"), fp.string("key"))
				newStr := firstNonEmpty(fp.string("newStr"), fp.string("targetContent"), fp.string("value"))
				if oldStr == "" || strings.ContainsAny(oldStr+newStr, "\x00\r\n") {
					return nil, nil, modelError("sedProfile 缺少有效的替换内容")
				}
				lines = append(lines, fmt.Sprintf("python3 -c 'import pathlib,sys; p=pathlib.Path(sys.argv[1]); p.write_text(p.read_text(encoding=\"utf-8\").replace(sys.argv[2],sys.argv[3]),encoding=\"utf-8\")' %s %s %s",
					shellSingleQuote(target), shellSingleQuote(oldStr), shellSingleQuote(newStr)))

			case "uncompress":
				src, err := validateBuiltinPath(firstNonEmpty(fp.string("filePath"), fp.string("srcPath"), fp.string("sourcePath")), false)
				if err != nil {
					return nil, nil, err
				}
				dst, err := validateBuiltinPath(firstNonEmpty(fp.string("destPath"), fp.string("targetPath"), fp.string("uncompressDir")), false)
				if err != nil {
					return nil, nil, err
				}
				// Safe extraction with traversal guard (ZipSlip / tar path-escape protection)
				lines = append(lines, fmt.Sprintf("mkdir -p %s && python3 -c 'import os,sys,tarfile,zipfile; src,dst=sys.argv[1],os.path.realpath(sys.argv[2])\nif zipfile.is_zipfile(src):\n with zipfile.ZipFile(src) as z:\n  for m in z.namelist():\n   t=os.path.realpath(os.path.join(dst,m))\n   if not (t==dst or t.startswith(dst+os.sep)): raise SystemExit(\"unsafe zip path\")\n  z.extractall(dst)\nelse:\n with tarfile.open(src) as tf:\n  for m in tf.getmembers():\n   t=os.path.realpath(os.path.join(dst,m.name))\n   if not (t==dst or t.startswith(dst+os.sep)): raise SystemExit(\"unsafe tar path\")\n  tf.extractall(dst)' %s %s",
					shellSingleQuote(dst), shellSingleQuote(src), shellSingleQuote(dst)))

			case "updatePermissions":
				target, err := validateBuiltinPath(firstNonEmpty(fp.string("filePath"), fp.string("targetPath"), fp.string("destPath")), false)
				if err != nil {
					return nil, nil, err
				}
				mode := strings.TrimSpace(firstNonEmpty(fp.string("mode"), fp.string("permissions"), fp.string("authority")))
				owner := strings.TrimSpace(firstNonEmpty(fp.string("owner"), fp.string("user")))
				group := strings.TrimSpace(fp.string("group"))
				if owner != "" && group != "" && !strings.Contains(owner, ":") {
					owner = owner + ":" + group
				}
				if mode == "" && owner == "" {
					return nil, nil, modelError("updatePermissions 至少需要提供 mode 或 owner")
				}
				if mode != "" {
					if !isExpressionOrMatch(mode, posixModePattern) {
						return nil, nil, modelError("updatePermissions 的 mode 须为 3-4 位八进制权限")
					}
					lines = append(lines, fmt.Sprintf("chmod %s %s", shellSingleQuote(mode), shellSingleQuote(target)))
				}
				if owner != "" {
					if !isExpressionOrMatch(owner, posixOwnerPattern) {
						return nil, nil, modelError("updatePermissions 的 owner 格式无效")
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
	spec, exports, err := modelScriptSpec(compiled)
	if err != nil {
		return nil, nil, err
	}
	spec["builtinStepType"] = kind
	return spec, exports, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isRemoteSendAPIStep(point document) bool {
	return point != nil &&
		point.string("stepType") == "sendAPI" &&
		strings.EqualFold(strings.TrimSpace(point.string("execMachine")), "remote")
}

// compileRemoteSendAPIToScript compiles a sendAPI step with execMachine=remote
// into a controlled POSIX curl script executed on managed target hosts via
// Go Agent or Salt 3008.6 (model_script.go), preserving method/headers/body/status check.
func compileRemoteSendAPIToScript(point document) (document, []modelScriptExport, error) {
	apiURL := strings.TrimSpace(point.string("apiUrl"))
	if apiURL == "" || len(apiURL) > 2048 || strings.ContainsAny(apiURL, "\x00\r\n") {
		return nil, nil, modelError("远程 sendAPI 步骤缺少有效 apiUrl")
	}
	if !strings.Contains(apiURL, "${") && !hasDeploymentFunction(apiURL) {
		lower := strings.ToLower(apiURL)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return nil, nil, modelError("远程 sendAPI 仅允许 http/https 协议")
		}
	}
	method := strings.ToUpper(strings.TrimSpace(point.string("apiType")))
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
	default:
		return nil, nil, modelError("远程 sendAPI 的 apiType 无效")
	}
	successCode := strings.TrimSpace(point.string("successCode"))
	if successCode == "" {
		successCode = "200"
	}
	if _, err := strconv.Atoi(successCode); err != nil {
		return nil, nil, modelError("远程 sendAPI 的 successCode 须为 HTTP 状态码整数")
	}

	var curlArgs []string
	curlArgs = append(curlArgs, "curl", "-sS", "--max-time", "30", "-X", shellSingleQuote(method))
	for _, h := range point.objects("headerList") {
		k := strings.TrimSpace(h.string("key"))
		v := h.string("value")
		if k == "" || strings.ContainsAny(k+v, "\x00\r\n:") {
			continue
		}
		curlArgs = append(curlArgs, "-H", shellSingleQuote(k+": "+v))
	}
	body := point.string("body")
	if body != "" {
		if len(body) > 16384 || strings.ContainsRune(body, '\x00') {
			return nil, nil, modelError("远程 sendAPI 请求体超出限制")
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

	compiled := document{
		"stepName":   point.string("stepName"),
		"stepType":   "script",
		"scriptType": "sh",
		"execUser":   defaultString(point.string("execUser"), "root"),
		"script":     script,
	}
	if point["hosts"] != nil {
		compiled["hosts"] = point["hosts"]
	} else {
		hostInfos := strings.TrimSpace(point.string("hostInfos"))
		if hostInfos == "" {
			hostInfos = `[{"hostName":"default","ip":"default"}]`
		}
		compiled["hostInfos"] = hostInfos
	}
	if t := point.string("timeOut"); t != "" {
		compiled["timeOut"] = t
	}
	spec, exports, err := modelScriptSpec(compiled)
	if err != nil {
		return nil, nil, err
	}
	spec["builtinStepType"] = "sendAPI:remote"
	return spec, exports, nil
}
