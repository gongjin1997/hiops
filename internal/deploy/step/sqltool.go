package step

import (
	"context"
	"errors"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"path/filepath"
	"strings"

	"hiops/internal/deploy/contract"
)

func (s Service) loadSQLToolSource(ctx context.Context, tx contract.AttachmentQueryer, app, sqlFile string) (string, error) {
	if sqlstep.HasParentPathSegment(sqlFile) {
		return "", errors.New("sqlFile 路径包含非法目录跳转")
	}
	// 1. S3/object-store reference (s3://bucket/key, legacy scheme, or size:md5:S3File:key)
	if strings.HasPrefix(sqlFile, "s3://") || (strings.HasPrefix(sqlFile, httpx.LegacyStoreScheme) || strings.HasPrefix(sqlFile, recordformat.V1().Reference.Object)) || strings.Contains(sqlFile, ":S3File:") {
		if !s.Store.Configured() {
			return "", errors.New("对象存储未配置")
		}
		bucket, key := s.KittingBucket, ""
		if strings.Contains(sqlFile, ":S3File:") {
			_, after, _ := strings.Cut(sqlFile, ":S3File:")
			key = strings.TrimPrefix(after, "/")
		} else {
			trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(sqlFile, "s3://"), httpx.LegacyStoreScheme), recordformat.V1().Reference.Object)
			b, k, ok := strings.Cut(trimmed, "/")
			if !ok || b == "" || k == "" {
				return "", errors.New("对象存储 SQL 路径格式无效")
			}
			bucket, key = b, k
		}
		data, err := s.Store.GetLimited(ctx, bucket, key, 4<<20)
		if err != nil {
			return "", errors.New("从对象存储下载 SQL 文件失败")
		}
		return string(data), nil
	}
	// 2. Check registered template attachment in unified software_artifacts.
	if data, pathStr, err := contract.FindTemplateAttachment(ctx, tx, sqlFile, app); err == nil {
		if len(data) > 0 {
			return string(data), nil
		}
		if pathStr != "" && s.KittingKitRoot != "" {
			if rel, relErr := filepath.Rel(filepath.Clean(s.KittingKitRoot), filepath.Clean(pathStr)); relErr == nil && !strings.HasPrefix(rel, "..") {
				if rawData, readErr := sqlstep.ReadKitFile(s.KittingKitRoot, rel, 4<<20); readErr == nil {
					return string(rawData), nil
				}
			}
		}
	}
	// 3. Local kit mount file (strictly confined under s.kittingKitRoot via os.OpenRoot)
	if s.KittingKitRoot != "" {
		data, err := sqlstep.ReadKitFile(s.KittingKitRoot, sqlFile, 4<<20)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", errors.New("未找到可读的 SQL 文件来源")
}

// splitSQLStatements splits a script on top-level semicolons. Strings, quoted
// names, dollar-quoted blocks and comments may contain semicolons themselves.
// A comment counts as one space.
func splitSQLStatements(script string) []string {
	var out []string
	var cur strings.Builder
	finish := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(script); {
		rest, size := script[i:], 1
		switch {
		case strings.HasPrefix(rest, "--"):
			if size = strings.IndexByte(rest, '\n'); size < 0 {
				size = len(rest)
			}
			cur.WriteByte(' ')
			i += size
			continue
		case strings.HasPrefix(rest, "/*"):
			cur.WriteByte(' ')
			i += blockCommentSize(rest)
			continue
		case rest[0] == ';':
			finish()
			i++
			continue
		case rest[0] == '\'':
			// E'…' is the one form where a backslash hides the next character.
			size = quotedSize(rest, i > 0 && (script[i-1] == 'E' || script[i-1] == 'e') && !insideName(script, i-1))
		case rest[0] == '"':
			size = quotedSize(rest, false)
		case rest[0] == '$' && !insideName(script, i):
			if tag, ok := matchDollarTag(rest); ok {
				size = len(rest)
				if end := strings.Index(rest[len(tag):], tag); end >= 0 {
					size = end + 2*len(tag)
				}
			}
		}
		cur.WriteString(rest[:size])
		i += size
	}
	finish()
	return out
}

// quotedSize is the length of the quoted text s starts with. A doubled quote belongs to it.
func quotedSize(s string, backslash bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] != s[0]:
		case i+1 < len(s) && s[i+1] == s[0]:
			i++
		default:
			return i + 1
		}
	}
	return len(s)
}

// blockCommentSize is the length of the comment s starts with. PostgreSQL nests them.
func blockCommentSize(s string) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// insideName reports whether the character before i continues a name or number.
func insideName(s string, i int) bool {
	return i > 0 && (nameByte(s[i-1]) || s[i-1] == '$')
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c >= 0x80
}

// matchDollarTag returns the $tag$ that s starts with. $1 is a parameter, not a tag.
func matchDollarTag(s string) (string, bool) {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '$':
			return s[:i+1], true
		case !nameByte(s[i]) || i == 1 && s[i] <= '9':
			return "", false
		}
	}
	return "", false
}
