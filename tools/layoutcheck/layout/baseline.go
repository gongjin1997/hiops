package layout

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// WriteCommand is the command that tightens the baseline.
const WriteCommand = "go run ./tools/layoutcheck -write-baseline"

const baselineHeader = `# 目录规范基线：启用目录规则时记录的存量违规，只能缩减，不能新增或调高。
# dir <目录> <代码文件数>：超过上限的目录；按业务拆出子目录后数量只能降低。
# test <文件>：尚未迁入 test/ 目录的测试文件；迁移后删除该行。
# testdata <目录>：尚未迁入 test/ 目录的测试数据；迁移后删除该行。
# 更新方式：` + WriteCommand + `（只删除或调低条目）。规则见 docs/开发指南.md 第 5 节。
`

// Baseline records the violations that existed when the rules were adopted.
// Entries may only be removed, and directory counts only lowered.
type Baseline struct {
	Dirs     map[string]int
	Tests    map[string]bool
	Testdata map[string]bool
}

// NewBaseline returns an empty baseline.
func NewBaseline() Baseline {
	return Baseline{Dirs: map[string]int{}, Tests: map[string]bool{}, Testdata: map[string]bool{}}
}

// ParseBaseline reads the format Format writes. Blank lines and lines that
// start with # are ignored; anything else that is not a well-formed entry,
// or repeats one, is an error.
func ParseBaseline(data []byte) (Baseline, error) {
	b := NewBaseline()
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		duplicate := false
		switch {
		case fields[0] == "dir" && len(fields) == 3:
			n, err := strconv.Atoi(fields[2])
			if err != nil || n < 1 {
				return Baseline{}, fmt.Errorf("基线第 %d 行：文件数必须是正整数：%q", i+1, line)
			}
			_, duplicate = b.Dirs[fields[1]]
			b.Dirs[fields[1]] = n
		case fields[0] == "test" && len(fields) == 2:
			duplicate = b.Tests[fields[1]]
			b.Tests[fields[1]] = true
		case fields[0] == "testdata" && len(fields) == 2:
			duplicate = b.Testdata[fields[1]]
			b.Testdata[fields[1]] = true
		default:
			return Baseline{}, fmt.Errorf("基线第 %d 行无法识别：%q", i+1, line)
		}
		if duplicate {
			return Baseline{}, fmt.Errorf("基线第 %d 行重复：%q", i+1, line)
		}
	}
	return b, nil
}

// Format writes the baseline with a header, entries sorted within each kind.
func (b Baseline) Format() []byte {
	var out bytes.Buffer
	out.WriteString(baselineHeader)
	for _, dir := range sortedKeys(b.Dirs) {
		fmt.Fprintf(&out, "dir %s %d\n", dir, b.Dirs[dir])
	}
	for _, file := range sortedKeys(b.Tests) {
		fmt.Fprintf(&out, "test %s\n", file)
	}
	for _, dir := range sortedKeys(b.Testdata) {
		fmt.Fprintf(&out, "testdata %s\n", dir)
	}
	return out.Bytes()
}

// Initial records every current violation. It is used once, when the rules
// are adopted, and refuses a report with strict findings, which no baseline
// excuses.
func Initial(r Report, max int) (Baseline, []Finding) {
	if len(r.Strict) > 0 {
		return Baseline{}, r.Strict
	}
	b := NewBaseline()
	for dir, n := range r.Counts {
		if n > max {
			b.Dirs[dir] = n
		}
	}
	for _, file := range r.Tests {
		b.Tests[file] = true
	}
	for _, dir := range r.Testdata {
		b.Testdata[dir] = true
	}
	return b, nil
}

// Check compares a report with the baseline. Besides new violations and
// grown directories it reports baseline entries that no longer match the
// tree: a directory that shrank or a test file that moved must leave the
// baseline, so that it cannot regress unnoticed.
func Check(r Report, b Baseline, max int) []Finding {
	tight, findings := Shrink(r, b, max)
	for dir, limit := range b.Dirs {
		n := r.Counts[dir]
		switch kept, ok := tight.Dirs[dir]; {
		case !ok:
			findings = append(findings, Finding{dir, fmt.Sprintf("已不超过上限（现 %d 个，基线 %d 个）：运行 %s 删除这条基线", n, limit, WriteCommand)})
		case kept < limit:
			findings = append(findings, Finding{dir, fmt.Sprintf("代码文件已从基线的 %d 个降到 %d 个：运行 %s 收紧基线", limit, n, WriteCommand)})
		}
	}
	for _, file := range sortedKeys(b.Tests) {
		if !tight.Tests[file] {
			findings = append(findings, Finding{file, "测试文件已迁移或删除：运行 " + WriteCommand + " 删除这条基线"})
		}
	}
	for _, dir := range sortedKeys(b.Testdata) {
		if !tight.Testdata[dir] {
			findings = append(findings, Finding{dir, "测试数据已迁移或删除：运行 " + WriteCommand + " 删除这条基线"})
		}
	}
	sortFindings(findings)
	return findings
}

// Shrink returns the baseline tightened to the report: entries that no
// longer apply are dropped and directory counts lowered. It never adds or
// raises an entry. The findings are the violations the baseline does not
// cover; a caller must not write the result while there are any.
func Shrink(r Report, b Baseline, max int) (Baseline, []Finding) {
	tight := NewBaseline()
	findings := append([]Finding(nil), r.Strict...)
	for dir, n := range r.Counts {
		if n <= max {
			continue
		}
		limit, ok := b.Dirs[dir]
		switch {
		case !ok:
			findings = append(findings, Finding{dir, fmt.Sprintf("有 %d 个代码文件，超过上限 %d：按业务新建子目录拆分", n, max)})
		case n > limit:
			findings = append(findings, Finding{dir, fmt.Sprintf("代码文件从基线的 %d 个增加到 %d 个：新代码放进按业务拆分的子目录，不要再往这里加文件", limit, n)})
			tight.Dirs[dir] = limit
		default:
			tight.Dirs[dir] = n
		}
	}
	for _, file := range r.Tests {
		if b.Tests[file] {
			tight.Tests[file] = true
			continue
		}
		findings = append(findings, Finding{file, "测试文件要放在同级的 test/ 目录，写成 <包名>_test 黑盒测试；要用未导出标识符时，先把被测逻辑拆成有导出接口的子包"})
	}
	for _, dir := range r.Testdata {
		if b.Testdata[dir] {
			tight.Testdata[dir] = true
			continue
		}
		findings = append(findings, Finding{dir, "测试数据要放在 test/testdata 下"})
	}
	sortFindings(findings)
	return tight, findings
}

// Len returns how many entries the baseline holds of each kind.
func (b Baseline) Len() (dirs, tests, testdata int) {
	return len(b.Dirs), len(b.Tests), len(b.Testdata)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
