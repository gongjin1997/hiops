package software

import (
	"path"
	"strings"
)

type transferIssue string

func (e transferIssue) Error() string { return string(e) }

// Directory names are data: even historic absolute paths remain in the
// current environment's file store and are never resolved on the Go host.
func logicalPath(raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\x00\r\n\\") {
		return "", transferIssue("文件路径无效")
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return "", transferIssue("文件路径无效")
		}
	}
	return path.Clean("/" + strings.TrimPrefix(raw, "/")), nil
}
