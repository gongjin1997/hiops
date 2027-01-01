package exec

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
)

// ScriptRules is one ordered snapshot of the selected environment's dictionary.
type ScriptRules struct {
	rules  []scriptRule
	digest string
}

type scriptRule struct {
	name  string
	match *regexp.Regexp
}

func ReadScriptRules(ctx context.Context, tx *sql.Tx, env string) (ScriptRules, error) {
	var result ScriptRules
	rows, err := tx.QueryContext(ctx, `
SELECT name,value FROM config_dictionaries
WHERE environment_id=$1 AND namespace='platform' AND parent_code='script_risk_patterns' AND value<>''
  AND NOT EXISTS (SELECT 1 FROM config_dictionaries
                  WHERE environment_id=$1 AND namespace='platform' AND code='script_risk_patterns' AND lower(value)='false')
ORDER BY order_num DESC NULLS LAST,created_at,code`, env)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	digest := sha256.New()
	for rows.Next() {
		var name, pattern string
		if err := rows.Scan(&name, &pattern); err != nil {
			return result, err
		}
		rule, _ := regexp.Compile(pattern)
		// Retain invalid entries in their original position. An earlier
		// matching rule still gives the same answer as the streamed reader.
		result.rules = append(result.rules, scriptRule{name: name, match: rule})
		digest.Write([]byte(name))
		digest.Write([]byte{0})
		digest.Write([]byte(pattern))
		digest.Write([]byte{0})
	}
	result.digest = hex.EncodeToString(digest.Sum(nil))
	return result, rows.Err()
}

// A nil source validates the selected rules and returns their fingerprint.
// Each expression sees the entire normalized byte stream, including matches
// across block boundaries, without constructing a second copy in memory.
func (rules ScriptRules) Check(ctx context.Context, source func() io.Reader) (string, error) {
	for _, rule := range rules.rules {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if rule.match == nil {
			return "", errors.New("环境脚本风险规则配置无效 " + rule.name)
		}
		if source == nil {
			continue
		}
		r := scriptRunes{r: bufio.NewReaderSize(source(), 64<<10), ctx: ctx}
		matched := rule.match.MatchReader(&r)
		if r.err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("无法读取脚本文件，请检查暂存空间")
		}
		if matched {
			return "", errors.New("触发环境脚本风险规则 " + rule.name)
		}
	}
	return rules.digest, nil
}

func (rules ScriptRules) Empty() bool { return len(rules.rules) == 0 }

type scriptRunes struct {
	r   *bufio.Reader
	ctx context.Context
	err error
}

// Match the registration policy's escaped CRLF and line-continuation
// normalization, even when a pair is split across two reads.
func (s *scriptRunes) ReadRune() (rune, int, error) {
	for {
		if s.r.Buffered() == 0 && s.ctx.Err() != nil {
			s.err = s.ctx.Err()
			return 0, 0, s.err
		}
		v, n, err := s.r.ReadRune()
		if err != nil && err != io.EOF {
			s.err = err
		}
		if v != '\\' || err != nil {
			return v, n, err
		}
		next, _ := s.r.Peek(3)
		if len(next) > 0 && next[0] == '\n' {
			_, _ = s.r.Discard(1)
			continue
		}
		if string(next) == "r\\n" {
			_, _ = s.r.Discard(2)
		}
		return v, n, nil
	}
}
