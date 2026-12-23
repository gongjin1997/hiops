package pack

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	defaultTimeout      = 30 * 60 // 一步默认最多做 30 分钟
	defaultCheckTimeout = 5 * 60  // 检查默认等 5 分钟，给服务留启动时间
)

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,39}$`)
	varPattern     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	fromPattern    = regexp.MustCompile(`^([a-z][a-z0-9-]*)\.([A-Z][A-Z0-9_]*)$`)
	refPattern     = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	knownField     = regexp.MustCompile(`cannot unmarshal`)
	reserved       = []string{"PATH", "HOME", "USER", "SHELL", "LANG", "PWD", "TERM", "IFS", "TMPDIR", "LD_PRELOAD", "LD_LIBRARY_PATH"}
	arches         = []string{"amd64", "arm64"}
	types          = []string{TypeText, TypeTextarea, TypeNumber, TypePort, TypePassword, TypeBool, TypeSelect}
)

// Parse 读 package.yaml，补上默认值。有问题时返回 Problems，每处带行号。
func Parse(data []byte) (*Spec, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, Problems{yamlProblem(err)}
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, Problems{{Text: "内容是空的，或者不是“字段: 值”的写法"}}
	}
	c := checker{root: doc.Content[0]}
	c.unknown(c.root, reflect.TypeOf(Spec{}))
	s := &Spec{}
	if err := c.root.Decode(s); err != nil {
		var ps Problems
		if errors.As(err, &ps) {
			c.found = append(c.found, ps...)
		} else {
			c.found = append(c.found, yamlProblem(err))
		}
		return nil, c.found
	}
	c.check(s)
	if len(c.found) > 0 {
		sort.SliceStable(c.found, func(i, j int) bool { return c.found[i].Line < c.found[j].Line })
		return nil, c.found
	}
	return s, nil
}

// yamlProblem 把解析库的英文错误换成能看懂的话，保留行号。
func yamlProblem(err error) Problem {
	text := err.Error()
	line := 0
	if m := regexp.MustCompile(`line (\d+)`).FindStringSubmatch(text); m != nil {
		line, _ = strconv.Atoi(m[1])
	}
	if knownField.MatchString(text) {
		return Problem{line, "值的写法不对，例如该写数字的地方写了文字"}
	}
	return Problem{line, "不是正确的 YAML，检查缩进、冒号后的空格和引号（" + strings.TrimPrefix(text, "yaml: ") + "）"}
}

type checker struct {
	root  *yaml.Node
	found Problems
}

// at 记一处问题，path 是字段路径，用来找行号；字段没写时用上一级的行号。
func (c *checker) at(text string, path ...any) {
	n, line := c.root, 0
	for _, key := range path {
		var next *yaml.Node
		switch k := key.(type) {
		case string:
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == k {
						line, next = n.Content[i].Line, n.Content[i+1]
					}
				}
			}
		case int:
			if n.Kind == yaml.SequenceNode && k < len(n.Content) {
				next = n.Content[k]
				line = next.Line
			}
		}
		if next == nil {
			break
		}
		n = next
	}
	c.found = append(c.found, Problem{line, text})
}

// unknown 找出写错名字的字段。
func (c *checker) unknown(n *yaml.Node, t reflect.Type) {
	switch t.Kind() {
	case reflect.Slice:
		if n.Kind == yaml.SequenceNode {
			for _, item := range n.Content {
				c.unknown(item, t.Elem())
			}
		}
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return
		}
		fields := map[string]reflect.Type{}
		var names []string
		for i := range t.NumField() {
			tag := t.Field(i).Tag.Get("yaml")
			fields[tag], names = t.Field(i).Type, append(names, tag)
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i]
			ft, ok := fields[key.Value]
			if !ok {
				c.found = append(c.found, Problem{key.Line, fmt.Sprintf("不认识的字段 %s，这里可以写 %s", key.Value, strings.Join(names, "、"))})
				continue
			}
			if seen[key.Value] {
				c.found = append(c.found, Problem{key.Line, key.Value + " 写了两次"})
			}
			seen[key.Value] = true
			c.unknown(n.Content[i+1], ft)
		}
	}
}

func (c *checker) check(s *Spec) {
	if !namePattern.MatchString(s.Name) {
		c.at("name 必填，用小写字母、数字和短横线，以字母开头，例如 elasticsearch", "name")
	}
	if !versionPattern.MatchString(string(s.Version)) {
		c.at("version 必填，例如 8.15.0", "version")
	}
	if s.Title == "" {
		s.Title = s.Name
	}
	switch s.Kind {
	case "":
		s.Kind = Product
	case Base, Product:
	default:
		c.at("kind 写 base（基础环境）或 product（产品）", "kind")
	}
	for _, a := range s.Requires.Arch {
		if !slices.Contains(arches, a) {
			c.at("arch 只支持 amd64、arm64", "requires", "arch")
		}
	}
	c.roles(s)
	names := c.params(s)
	if len(s.Install) == 0 {
		c.at("install 必填，至少写一步", "install")
	}
	c.steps(s, "install", s.Install, names, false)
	c.steps(s, "upgrade", s.Upgrade, names, false)
	c.steps(s, "uninstall", s.Uninstall, names, false)
	c.steps(s, "check", s.Check, names, true)
	c.outputs(s, names)
}

func (c *checker) roles(s *Spec) {
	one := 1
	if len(s.Hosts) == 0 {
		s.Hosts = []Role{{Role: "node", Title: "安装到", Min: &one, Max: 1}}
	}
	seen := map[string]bool{}
	for i := range s.Hosts {
		r := &s.Hosts[i]
		if !namePattern.MatchString(r.Role) {
			c.at("role 必填，用小写字母、数字和短横线，例如 master", "hosts", i, "role")
		}
		if seen[r.Role] {
			c.at("角色 "+r.Role+" 写了两次", "hosts", i, "role")
		}
		seen[r.Role] = true
		if r.Title == "" {
			r.Title = r.Role
		}
		if r.Min == nil {
			r.Min = &one
		}
		if *r.Min < 0 || r.Max < 0 || (r.Max > 0 && r.Max < *r.Min) {
			c.at("min、max 不能是负数，max 不能小于 min", "hosts", i)
		}
	}
}

func (c *checker) on(s *Spec, on List, path ...any) {
	var all []string
	for _, r := range s.Hosts {
		all = append(all, r.Role)
	}
	for _, role := range on {
		if !slices.Contains(all, role) {
			c.at(fmt.Sprintf("没有角色 %s，hosts 里有 %s", role, strings.Join(all, "、")), path...)
		}
	}
}

func (c *checker) params(s *Spec) map[string]bool {
	names := map[string]bool{}
	for _, name := range Builtins(s) {
		names[name] = true
	}
	for i := range s.Params {
		p := &s.Params[i]
		where := func(field string) []any { return []any{"params", i, field} }
		switch {
		case !varPattern.MatchString(p.Name):
			c.at("参数的 name 必填，用大写字母、数字和下划线，例如 ES_PORT", where("name")...)
		case strings.HasPrefix(p.Name, "HIOPS_") || slices.Contains(reserved, p.Name):
			c.at("参数不能叫 "+p.Name+"，这个名字系统要用", where("name")...)
		case names[p.Name]:
			c.at("参数 "+p.Name+" 写了两次", where("name")...)
		}
		names[p.Name] = true
		if p.Title == "" {
			p.Title = p.Name
		}
		if p.Type == "" {
			p.Type = TypeText
		}
		if !slices.Contains(types, p.Type) {
			c.at("type 写 "+strings.Join(types, "、")+" 里的一个", where("type")...)
		}
		if p.Generate && p.Type != TypePassword {
			c.at("generate 只能用在 password 上", where("generate")...)
		}
		if (p.Type == TypeSelect) != (len(p.Options) > 0) {
			c.at("select 要写 options，其他类型不写", where("options")...)
		}
		if p.From != "" && !fromPattern.MatchString(p.From) {
			c.at("from 写成“包名.输出名”，例如 elasticsearch.URL", where("from")...)
		}
		c.on(s, p.On, where("on")...)
		if p.Default != nil {
			if p.Type == TypePassword {
				c.at("密码不要写默认值，用 generate: true 让平台生成", where("default")...)
			} else if err := p.Valid(string(*p.Default)); err != nil {
				c.at("默认值不对："+err.Error(), where("default")...)
			}
		}
	}
	return names
}

func (c *checker) steps(s *Spec, field string, steps []Step, names map[string]bool, check bool) {
	for i := range steps {
		st := &steps[i]
		kinds := 0
		for _, v := range []string{st.Run, st.HTTP, st.TCP} {
			if strings.TrimSpace(v) != "" {
				kinds++
			}
		}
		if kinds != 1 {
			c.at("每一步写 run、http、tcp 里的一个", field, i)
		}
		if st.Name == "" {
			c.at("每一步都要有 name，安装时显示给人看", field, i)
		}
		if st.Expect != "" && st.HTTP == "" {
			c.at("expect 只能和 http 一起用", field, i, "expect")
		}
		if st.Timeout == 0 {
			st.Timeout = defaultTimeout
			if check || st.Run == "" {
				st.Timeout = defaultCheckTimeout
			}
		}
		c.on(s, st.On, field, i, "on")
		if st.HTTP != "" && !strings.HasPrefix(st.HTTP, "http://") && !strings.HasPrefix(st.HTTP, "https://") {
			c.at("http 写完整地址，例如 http://${HIOPS_IP}:${ES_PORT}/", field, i, "http")
		}
	}
}

func (c *checker) outputs(s *Spec, names map[string]bool) {
	seen := map[string]bool{}
	for i := range s.Outputs {
		o := &s.Outputs[i]
		if !varPattern.MatchString(o.Name) {
			c.at("输出的 name 必填，用大写字母、数字和下划线，例如 URL", "outputs", i, "name")
		}
		if seen[o.Name] {
			c.at("输出 "+o.Name+" 写了两次", "outputs", i, "name")
		}
		seen[o.Name] = true
		if o.Title == "" {
			o.Title = o.Name
		}
		if o.Value == "" {
			c.at("输出要写 value，例如 http://${HIOPS_FIRST}:${ES_PORT}", "outputs", i, "value")
		}
		for _, name := range Refs(string(o.Value)) {
			if p := s.Param(name); p != nil && p.Type == TypePassword {
				o.Secret = true
			}
		}
	}
}

// Valid 检查填的值合不合类型。空值由调用方按是否必填处理。
func (p Param) Valid(v string) error {
	switch p.Type {
	case TypeNumber:
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return errors.New("要写数字")
		}
	case TypePort:
		if n, err := strconv.Atoi(v); err != nil || n < 1 || n > 65535 {
			return errors.New("端口是 1 到 65535 的数字")
		}
	case TypeBool:
		if v != "true" && v != "false" {
			return errors.New("只能是 true 或 false")
		}
	case TypeSelect:
		for _, o := range p.Options {
			if string(o.Value) == v {
				return nil
			}
		}
		return errors.New("不在可选的值里")
	case TypeText, TypePassword:
		if strings.ContainsAny(v, "\n\r\x00") {
			return errors.New("不能换行")
		}
	}
	if strings.ContainsRune(v, 0) {
		return errors.New("有不能用的字符")
	}
	return nil
}

// Source 拆开参数的 from。
func (p Param) Source() (pkg, output string) {
	if m := fromPattern.FindStringSubmatch(p.From); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

// RoleVar 把角色名换成变量名里的写法：kube-master → KUBE_MASTER。
func RoleVar(role string) string {
	return strings.ToUpper(strings.ReplaceAll(role, "-", "_"))
}

// Builtins 是平台给每一步的变量名。
func Builtins(s *Spec) []string {
	names := []string{
		"HIOPS_ACTION", "HIOPS_INSTALL", "HIOPS_PACKAGE", "HIOPS_VERSION", "HIOPS_OLD_VERSION",
		"HIOPS_IP", "HIOPS_HOSTNAME", "HIOPS_ROLE", "HIOPS_INDEX", "HIOPS_ARCH",
		"HIOPS_HOSTS", "HIOPS_NAMES", "HIOPS_FIRST", "HIOPS_REMOVED", "HIOPS_OUTPUT", "HIOPS_BIN",
	}
	for _, r := range s.Hosts {
		names = append(names, "HIOPS_HOSTS_"+RoleVar(r.Role), "HIOPS_NAMES_"+RoleVar(r.Role), "HIOPS_FIRST_"+RoleVar(r.Role))
	}
	return names
}

// Refs 列出文字里用到的 ${名字}。
func Refs(text string) []string {
	var names []string
	for _, m := range refPattern.FindAllStringSubmatch(text, -1) {
		names = append(names, m[1])
	}
	return names
}

// Expand 把 ${名字} 换成值。没有的名字原样留着，由调用方决定算不算错。
func Expand(text string, env map[string]string) (out string, missing []string) {
	out = refPattern.ReplaceAllStringFunc(text, func(ref string) string {
		name := ref[2 : len(ref)-1]
		if v, ok := env[name]; ok {
			return v
		}
		missing = append(missing, name)
		return ref
	})
	return out, missing
}
