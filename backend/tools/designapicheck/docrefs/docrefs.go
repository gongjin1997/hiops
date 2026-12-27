// Package docrefs checks the references that point at the repository's living
// documents: section names cited from code and documents must be headings that
// exist, sections are cited by name and never by number, and relative Markdown
// links must reach a file and a heading.
package docrefs

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Finding is one broken reference.
type Finding struct {
	File    string
	Line    int
	Message string
}

func (f Finding) String() string { return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Message) }

// cited maps the names used in citations to the documents they name.
var cited = map[string]string{
	"DESIGN.md": "DESIGN.md",
	"页面设计":      "docs/design/页面设计.md",
	"开发指南":      "docs/开发指南.md",
	"系统架构":      "docs/架构.md",
}

// Documents lists the living documents. Records such as the work log, decisions
// and release notes keep what was true when written, so they are not checked.
var Documents = []string{
	"AGENTS.md", "README.md", "DESIGN.md", "frontend/README.md",
	"docs/架构.md", "docs/开发指南.md", "docs/design/页面设计.md",
	"docs/接口文档.md", "docs/用户手册.md", "docs/运维手册.md", "docs/配置说明.md", "docs/发行包使用.md",
}

// codeRoots holds the directories whose comments and messages may cite documents.
var codeRoots = []string{"backend/cmd", "backend/internal", "backend/tools", "scripts", "frontend/src", "frontend/scripts"}

var (
	codeExt = map[string]bool{
		".go": true, ".ts": true, ".tsx": true, ".css": true, ".mjs": true, ".cjs": true, ".js": true, ".py": true, "": true,
	}
	skipDir = map[string]bool{"node_modules": true, "dist": true, "testdata": true, "docrefs": true}

	named    = regexp.MustCompile(`(DESIGN\.md|页面设计|开发指南|系统架构)(?:\.md)?((?:「[^」]+」)+)`)
	name     = regexp.MustCompile(`「([^」]+)」`)
	numbered = regexp.MustCompile(`(?:DESIGN(?:\.md)?|页面设计(?:\.md)?|开发指南(?:\.md)?)(?: ?§ ?| )[0-9]+\.[0-9]+`)
	link     = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	heading  = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*$`)
	anchorID = regexp.MustCompile(`<a id="([^"]+)"`)
)

type outline struct {
	titles  map[string]bool
	anchors map[string]bool
}

func parse(text string) outline {
	o := outline{titles: map[string]bool{}, anchors: map[string]bool{}}
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for _, m := range anchorID.FindAllStringSubmatch(line, -1) {
			o.anchors[m[1]] = true
		}
		m := heading.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := strings.ReplaceAll(m[1], "`", "")
		o.titles[title] = true
		slug := slugify(title)
		for n := 1; o.anchors[slug]; n++ {
			slug = fmt.Sprintf("%s-%d", slugify(title), n)
		}
		o.anchors[slug] = true
	}
	return o
}

// slugify follows GitHub's heading anchors: lower case, spaces become hyphens,
// and punctuation other than hyphens and underscores is dropped.
func slugify(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

type checker struct {
	root     string
	outlines map[string]*outline
	findings []Finding
}

func (c *checker) outline(rel string) (*outline, error) {
	if o, ok := c.outlines[rel]; ok {
		return o, nil
	}
	raw, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	o := parse(string(raw))
	c.outlines[rel] = &o
	return &o, nil
}

func (c *checker) add(file string, line int, format string, args ...any) {
	c.findings = append(c.findings, Finding{file, line, fmt.Sprintf(format, args...)})
}

func (c *checker) citations(file string, n int, line string) error {
	for _, m := range named.FindAllStringSubmatch(line, -1) {
		doc := cited[m[1]]
		o, err := c.outline(doc)
		if err != nil {
			return err
		}
		for _, s := range name.FindAllStringSubmatch(m[2], -1) {
			if !o.titles[s[1]] {
				c.add(file, n, "%s 没有“%s”这一节", doc, s[1])
			}
		}
	}
	if m := numbered.FindString(line); m != "" {
		c.add(file, n, "“%s”用了章节编号，改成章节名，例如 DESIGN.md「表格」", m)
	}
	return nil
}

func (c *checker) links(file string, n int, line string) error {
	for _, m := range link.FindAllStringSubmatch(line, -1) {
		target, anchor, _ := strings.Cut(m[1], "#")
		if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "/") {
			continue
		}
		rel := file
		if target != "" {
			rel = path.Join(path.Dir(file), target)
		}
		if _, err := os.Stat(filepath.Join(c.root, filepath.FromSlash(rel))); err != nil {
			c.add(file, n, "链接的文件不存在：%s", m[1])
			continue
		}
		if anchor == "" || path.Ext(rel) != ".md" {
			continue
		}
		o, err := c.outline(rel)
		if err != nil {
			return err
		}
		if !o.anchors[anchor] {
			c.add(file, n, "%s 里没有锚点 #%s", rel, anchor)
		}
	}
	return nil
}

func (c *checker) file(rel string, markdown bool) error {
	raw, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	fenced := false
	for i, line := range strings.Split(string(raw), "\n") {
		if markdown && strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		}
		if fenced {
			continue
		}
		if err := c.citations(rel, i+1, line); err != nil {
			return err
		}
		if markdown {
			if err := c.links(rel, i+1, line); err != nil {
				return err
			}
		}
	}
	return nil
}

// Check scans the tree under root. Documents and directories that a tree does
// not have are skipped, except a cited document, which must exist.
func Check(root string) ([]Finding, error) {
	c := &checker{root: root, outlines: map[string]*outline{}}
	for _, doc := range Documents {
		if err := c.file(doc, true); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	for _, dir := range codeRoots {
		base := filepath.Join(root, filepath.FromSlash(dir))
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skipDir[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !codeExt[filepath.Ext(p)] {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			return c.file(filepath.ToSlash(rel), false)
		})
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(c.findings, func(i, j int) bool {
		a, b := c.findings[i], c.findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return c.findings, nil
}

// Run prints what Check finds and returns the process exit code.
func Run(root string, stdout, stderr io.Writer) int {
	findings, err := Check(root)
	if err != nil {
		fmt.Fprintf(stderr, "docrefs: %v\n", err)
		return 2
	}
	for _, f := range findings {
		fmt.Fprintln(stderr, f)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "FAIL docrefs: %d 处引用对不上\n", len(findings))
		return 1
	}
	fmt.Fprintln(stdout, "PASS docrefs: 代码和文档里的章节引用、相对链接都对得上")
	return 0
}
