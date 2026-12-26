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
	if _, data, pathStr, err := contract.FindTemplateAttachment(ctx, tx, sqlFile, app); err == nil {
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

// splitSQLStatements splits a SQL script on top-level semicolons while respecting
// single-quoted strings, PostgreSQL dollar-quoted blocks, and -- / /* */ comments.
func splitSQLStatements(script string) []string {
	var out []string
	var cur strings.Builder
	inSingle := false
	inLineComment := false
	inBlockComment := false
	dollarTag := ""

	for i := 0; i < len(script); i++ {
		c := script[i]
		var next byte
		if i+1 < len(script) {
			next = script[i+1]
		}
		if inLineComment {
			if c == '\n' {
				inLineComment = false
				cur.WriteByte(c)
			}
			continue
		}
		if inBlockComment {
			if c == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(script[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			cur.WriteByte(c)
			continue
		}
		if inSingle {
			cur.WriteByte(c)
			if c == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if c == '-' && next == '-' {
			inLineComment = true
			i++
			continue
		}
		if c == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if c == '\'' {
			inSingle = true
			cur.WriteByte(c)
			continue
		}
		if c == '$' {
			if tag, ok := matchDollarTag(script[i:]); ok {
				dollarTag = tag
				cur.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}
		if c == ';' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
	}
	return "", false
}
