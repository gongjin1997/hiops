package step

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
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

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func BuiltinPath(p string, destructive bool) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || len(p) > 512 || strings.ContainsAny(p, "\x00\r\n") {
		return "", contract.ModelError("文件路径无效或包含非法字符")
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

// CompileRegisteredAction turns one checked host step into the POSIX script that
// the node runs with /bin/sh. Account steps locate their tools under
// /usr/sbin:/sbin:/usr/bin:/bin without widening the node's PATH. The bytes are
// what an administrator approved: changing them invalidates every registration.
func CompileRegisteredAction(point contract.Document) (string, error) {
	return compileAction(point, true)
}

// CompileLegacyRegisteredAction compiles the bytes that the five account steps
// had before they located their tools, so that registrations approved back then
// still match. Other steps return an empty string.
func CompileLegacyRegisteredAction(point contract.Document) (string, error) {
	switch point.String("stepType") {
	case "addGroup", "delGroup", "addUser", "delUser", "updateUser":
		return compileAction(point, false)
	}
	return "", nil
}

func compileAction(point contract.Document, locate bool) (string, error) {
	if point["script"] != nil || point["scriptParams"] != nil {
		return "", contract.ModelError("主机操作不能包含自定义脚本或参数")
	}
	if !contract.IACFileUserRegex.MatchString(point.String("execUser")) {
		return "", contract.ModelError("主机操作的执行账号无效")
	}
	if _, err := contract.ReadIACHosts(point["hosts"]); err != nil {
		return "", err
	}
	lines := []string{"set -eu"}
	kind := point.String("stepType")
	switch kind {
	case "addGroup":
		groupName := strings.TrimSpace(point.String("groupName"))
		if !posixAccountPattern.MatchString(groupName) {
			return "", contract.ModelError("addGroup 的 groupName 格式无效")
		}
		gid := strings.TrimSpace(point.String("gid"))
		if gid != "" {
			if n, err := strconv.Atoi(gid); err != nil || n < 0 || n > 65535 {
				return "", contract.ModelError("addGroup 的 gid 须为有效整数")
			}
		}
		if locate {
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
		if !posixAccountPattern.MatchString(groupName) {
			return "", contract.ModelError("delGroup 的 groupName 格式无效")
		}
		if strings.EqualFold(groupName, "root") {
			return "", contract.ModelError("禁止删除 root 系统用户组")
		}
		if locate {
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
		if !posixAccountPattern.MatchString(userName) {
			return "", contract.ModelError("addUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return "", contract.ModelError("禁止通过 addUser 覆盖 root 账号")
		}
		password := point.String("password")
		if strings.TrimSpace(password) == "" {
			return "", contract.ModelError("addUser 缺少 password 参数")
		}
		groupName := strings.TrimSpace(point.String("groupName"))
		if groupName != "" && !posixAccountPattern.MatchString(groupName) {
			return "", contract.ModelError("addUser 的 groupName 格式无效")
		}
		homeDir := strings.TrimSpace(point.String("homeDir"))
		if homeDir != "" {
			if _, err := BuiltinPath(homeDir, false); err != nil {
				return "", err
			}
		}
		if locate {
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
		if !posixAccountPattern.MatchString(userName) {
			return "", contract.ModelError("delUser 的 userName 格式无效")
		}
		if strings.EqualFold(userName, "root") {
			return "", contract.ModelError("禁止删除 root 账号")
		}
		if locate {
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
		if !posixAccountPattern.MatchString(userName) {
			return "", contract.ModelError("updateUser 的 userName 格式无效")
		}
		groupName := strings.TrimSpace(point.String("groupName"))
		if groupName != "" && !posixAccountPattern.MatchString(groupName) {
			return "", contract.ModelError("updateUser 的 groupName 格式无效")
		}
		password := point.String("password")
		if locate {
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
			return "", contract.ModelError(kind + " 必须提供 1 到 100 条 fileParams 参数")
		}
		for idx, fp := range fileParams {
			if fp == nil {
				return "", contract.ModelError(fmt.Sprintf("%s 的第 %d 条 fileParams 无效", kind, idx+1))
			}
			switch kind {
			case "copyFile":
				src, err := BuiltinPath(fp.String("srcPath"), false)
				if err != nil {
					return "", err
				}
				dst, err := BuiltinPath(fp.String("destPath"), false)
				if err != nil {
					return "", err
				}
				lines = append(lines, fmt.Sprintf("mkdir -p \"$(dirname %s)\" && cp -af %s %s",
					shellSingleQuote(dst), shellSingleQuote(src), shellSingleQuote(dst)))

			case "deleteFile":
				target, err := BuiltinPath(fp.String("filePath"), true)
				if err != nil {
					return "", err
				}
				lines = append(lines, fmt.Sprintf("rm -rf -- %s", shellSingleQuote(target)))

			case "sedProfile":
				target, err := BuiltinPath(fp.String("filePath"), false)
				if err != nil {
					return "", err
				}
				oldStr, newStr := fp.String("oldStr"), fp.String("newStr")
				if strings.TrimSpace(oldStr) == "" || strings.ContainsAny(oldStr+newStr, "\x00\r\n") {
					return "", contract.ModelError("sedProfile 缺少有效的替换内容")
				}
				lines = append(lines, fmt.Sprintf("python3 -c 'import pathlib,sys; p=pathlib.Path(sys.argv[1]); p.write_text(p.read_text(encoding=\"utf-8\").replace(sys.argv[2],sys.argv[3]),encoding=\"utf-8\")' %s %s %s",
					shellSingleQuote(target), shellSingleQuote(oldStr), shellSingleQuote(newStr)))

			case "uncompress":
				src, err := BuiltinPath(fp.String("filePath"), false)
				if err != nil {
					return "", err
				}
				dst, err := BuiltinPath(fp.String("destPath"), false)
				if err != nil {
					return "", err
				}
				// Reject links and special entries before extraction. Checking
				// realpath alone misses links created by the archive.
				lines = append(lines, fmt.Sprintf("mkdir -p %s && python3 -I -c %s %s %s", shellSingleQuote(dst), shellSingleQuote(extractRegularFiles), shellSingleQuote(src), shellSingleQuote(dst)))

			case "updatePermissions":
				target, err := BuiltinPath(fp.String("filePath"), false)
				if err != nil {
					return "", err
				}
				mode := strings.TrimSpace(fp.String("mode"))
				owner := strings.TrimSpace(fp.String("owner"))
				if mode == "" && owner == "" {
					return "", contract.ModelError("updatePermissions 至少需要提供 mode 或 owner")
				}
				if mode != "" {
					if !posixModePattern.MatchString(mode) {
						return "", contract.ModelError("updatePermissions 的 mode 须为 3-4 位八进制权限")
					}
					lines = append(lines, fmt.Sprintf("chmod %s %s", shellSingleQuote(mode), shellSingleQuote(target)))
				}
				if owner != "" {
					if !posixOwnerPattern.MatchString(owner) {
						return "", contract.ModelError("updatePermissions 的 owner 格式无效")
					}
					lines = append(lines, fmt.Sprintf("chown %s %s", shellSingleQuote(owner), shellSingleQuote(target)))
				}
			}
		}
	default:
		return "", contract.ModelError("不支持的主机步骤: " + kind)
	}

	script := strings.Join(lines, "\n")
	if len(script) > 64<<10 || strings.ContainsRune(script, 0) {
		return "", contract.ModelError("主机操作的脚本过长或含非法字符")
	}
	return script, nil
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
