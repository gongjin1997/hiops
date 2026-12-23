// forbiddenterms 检查仓库里有没有出现不该出现的名称，命令行：go run ./tools/forbiddenterms
//
// 名单在 tools/forbidden-terms.b64，编了码，免得名单自己就违反规则：一行一条，s 是出现在哪儿都算，w 是整个单词才算。
// 发现了只说文件、行号和第几条规则，要看是什么词：sed -n '<行>p' 名单文件，把第二列用 base64 -d 解开。
package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const list = "tools/forbidden-terms.b64"

type rule struct {
	line  int // 在名单里的行号
	word  bool
	match *regexp.Regexp
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	raw, err := os.ReadFile(list)
	if err != nil {
		return err
	}
	rules, err := parse(string(raw))
	if err != nil {
		return err
	}
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return err
	}
	files, hits := 0, 0
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		data, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue // 刚删掉，还没提交
		}
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			continue // 图片、字体、压缩包
		}
		files++
		for _, hit := range scan(string(data), rules) {
			fmt.Printf("%s:%d：碰到第 %d 行的规则\n", name, hit[0], hit[1])
			hits++
		}
	}
	if hits > 0 {
		return fmt.Errorf("有 %d 处不该出现的名称", hits)
	}
	fmt.Printf("名称检查通过：%d 个文件\n", files)
	return nil
}

func parse(text string) ([]rule, error) {
	var rules []rule
	for i, line := range strings.Split(text, "\n") {
		kind, code, _ := strings.Cut(strings.TrimSpace(line), " ")
		if kind == "" || strings.HasPrefix(kind, "#") {
			continue
		}
		term, err := base64.StdEncoding.DecodeString(code)
		if err != nil || len(term) == 0 || kind != "s" && kind != "w" {
			return nil, fmt.Errorf("%s 第 %d 行写得不对", list, i+1)
		}
		expr := "(?i)" + string(term)
		if kind == "w" {
			expr = "(?i)^(?:" + string(term) + ")$"
		}
		match, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("%s 第 %d 行不是正确的正则", list, i+1)
		}
		rules = append(rules, rule{i + 1, kind == "w", match})
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("%s 是空的", list)
	}
	return rules, nil
}

// integrity 是 package-lock.json 里的校验值，一串随机字母，碰上了不算。
var integrity = regexp.MustCompile(`"integrity": "sha512-[A-Za-z0-9+/=]+"`)

// scan 返回每一处的行号和规则行号。
func scan(text string, rules []rule) (hits [][2]int) {
	for i, line := range strings.Split(text, "\n") {
		line = integrity.ReplaceAllString(line, "")
		all := words(line)
		for _, r := range rules {
			found := !r.word && r.match.MatchString(line)
			for _, w := range all {
				found = found || r.word && r.match.MatchString(w)
			}
			if found {
				hits = append(hits, [2]int{i + 1, r.line})
			}
		}
	}
	return hits
}

// words 把一行拆成单词，fooBar、HTTPServer 这种连写的也拆开。
func words(line string) []string {
	var out []string
	for _, token := range strings.FieldsFunc(line, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		rs, start := []rune(token), 0
		for i := 1; i < len(rs); i++ {
			next := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsUpper(rs[i]) && (!unicode.IsUpper(rs[i-1]) || next) {
				out, start = append(out, string(rs[start:i])), i
			}
		}
		out = append(out, string(rs[start:]))
	}
	return out
}
