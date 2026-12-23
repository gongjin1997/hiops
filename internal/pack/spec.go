// Package pack 读、校验、打包安装包。
//
// 安装包是一个目录，也可以打成 tar.gz、tar 或 zip：根上一个 package.yaml，旁边放脚本和文件。
// 基础环境（ES、数据库、K8s）和产品用同一种格式，写法见 docs/安装包格式.md。
package pack

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// File 是安装包说明文件的名字。
const File = "package.yaml"

// Spec 是 package.yaml 的内容。
type Spec struct {
	Name        string   `yaml:"name" json:"name"`
	Title       string   `yaml:"title" json:"title"`
	Version     Text     `yaml:"version" json:"version"`
	Kind        string   `yaml:"kind" json:"kind"`
	Description string   `yaml:"description" json:"description"`
	Requires    Requires `yaml:"requires" json:"requires"`
	Hosts       []Role   `yaml:"hosts" json:"hosts"`
	Params      []Param  `yaml:"params" json:"params"`
	Install     []Step   `yaml:"install" json:"install"`
	Upgrade     []Step   `yaml:"upgrade" json:"upgrade"`
	Uninstall   []Step   `yaml:"uninstall" json:"uninstall"`
	Check       []Step   `yaml:"check" json:"check"`
	Outputs     []Output `yaml:"outputs" json:"outputs"`
}

// 安装包的两类。
const (
	Base    = "base"
	Product = "product"
)

// Requires 是对机器的最低要求，不写就不检查。
type Requires struct {
	Arch   List `yaml:"arch" json:"arch"`
	CPU    int  `yaml:"cpu" json:"cpu"`
	Memory Size `yaml:"memory" json:"memory"`
	Disk   Size `yaml:"disk" json:"disk"`
}

// Role 是一种机器角色，例如 K8s 的 master 和 worker。
type Role struct {
	Role  string `yaml:"role" json:"role"`
	Title string `yaml:"title" json:"title"`
	Help  string `yaml:"help" json:"help"`
	Min   *int   `yaml:"min" json:"min"`
	Max   int    `yaml:"max" json:"max"` // 0 表示不限
}

// 参数类型。
const (
	TypeText     = "text"
	TypeTextarea = "textarea"
	TypeNumber   = "number"
	TypePort     = "port"
	TypePassword = "password"
	TypeBool     = "bool"
	TypeSelect   = "select"
)

// Param 是安装时要填的一项，脚本里按 Name 当环境变量用。
type Param struct {
	Name     string   `yaml:"name" json:"name"`
	Title    string   `yaml:"title" json:"title"`
	Type     string   `yaml:"type" json:"type"`
	Default  *Text    `yaml:"default" json:"default"`
	Optional bool     `yaml:"optional" json:"optional"`
	Help     string   `yaml:"help" json:"help"`
	Options  []Option `yaml:"options" json:"options"`
	Generate bool     `yaml:"generate" json:"generate"` // 密码留空时由平台生成
	From     string   `yaml:"from" json:"from"`         // 取自别的安装：包名.输出名
	On       List     `yaml:"on" json:"on"`             // 端口在哪些角色的机器上用，默认全部
}

// Option 是下拉框的一项，可以只写值。
type Option struct {
	Value Text   `yaml:"value" json:"value"`
	Title string `yaml:"title" json:"title"`
}

// Step 是一步：在选中的机器上执行一段命令，或者检查一个地址。
type Step struct {
	Name    string   `yaml:"name" json:"name"`
	On      List     `yaml:"on" json:"on"`         // 角色，不写就是全部机器
	First   bool     `yaml:"first" json:"first"`   // 只在第一台上做
	Serial  bool     `yaml:"serial" json:"serial"` // 一台一台做，默认同时做
	Run     string   `yaml:"run" json:"run"`
	HTTP    string   `yaml:"http" json:"http"`
	TCP     string   `yaml:"tcp" json:"tcp"`
	Expect  string   `yaml:"expect" json:"expect"` // HTTP 返回里要有的文字
	Timeout Duration `yaml:"timeout" json:"timeout"`
}

// Output 是装好以后给人看、给别的安装包用的结果，例如访问地址。
type Output struct {
	Name   string `yaml:"name" json:"name"`
	Title  string `yaml:"title" json:"title"`
	Value  Text   `yaml:"value" json:"value"`
	Secret bool   `yaml:"secret" json:"secret"`
}

// RoleTitle 返回角色的中文名。
func (s *Spec) RoleTitle(role string) string {
	for _, r := range s.Hosts {
		if r.Role == role {
			return r.Title
		}
	}
	return role
}

// Param 按名字找参数。
func (s *Spec) Param(name string) *Param {
	for i := range s.Params {
		if s.Params[i].Name == name {
			return &s.Params[i]
		}
	}
	return nil
}

// Required 报告这一项是不是必须由人填。
func (p Param) Required() bool {
	return p.Default == nil && !p.Optional && !p.Generate && p.Type != TypeBool
}

// Text 接受 YAML 里的任意单个值，按写的样子当文字，例如 9200、1.10、true。
type Text string

func (t *Text) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return lineErr(n, "这里只能写一个值")
	}
	if n.Tag == "!!null" {
		*t = ""
		return nil
	}
	*t = Text(n.Value)
	return nil
}

// List 接受一个值或一组值。
type List []string

func (l *List) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Tag != "!!null" {
			*l = List{n.Value}
		}
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		return lineErr(n, "这里写一个值，或者用 [a, b] 写几个")
	}
	for _, c := range n.Content {
		if c.Kind != yaml.ScalarNode {
			return lineErr(c, "这里只能写一个值")
		}
		*l = append(*l, c.Value)
	}
	return nil
}

func (l List) has(v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func (o *Option) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*o = Option{Value: Text(n.Value), Title: n.Value}
		return nil
	}
	type plain Option
	if err := n.Decode((*plain)(o)); err != nil {
		return err
	}
	if o.Title == "" {
		o.Title = string(o.Value)
	}
	return nil
}

// Size 是字节数，写成 4G、512M。
type Size int64

func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	v := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(n.Value)), "B")
	unit := int64(1)
	if len(v) > 0 {
		if i := strings.IndexByte("KMGT", v[len(v)-1]); i >= 0 {
			unit, v = 1<<(10*(i+1)), v[:len(v)-1]
		}
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f < 0 {
		return lineErr(n, "大小写成 4G、512M 这样，现在是 "+strconv.Quote(n.Value))
	}
	*s = Size(f * float64(unit))
	return nil
}

// Duration 是秒数，写成 90s、30m、2h。
type Duration int

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil || v < time.Second || v > 24*time.Hour {
		return lineErr(n, "时长写成 90s、30m、2h 这样，最长 24h，现在是 "+strconv.Quote(n.Value))
	}
	*d = Duration(v / time.Second)
	return nil
}

func lineErr(n *yaml.Node, msg string) error {
	return Problems{{Line: n.Line, Text: msg}}
}

// Problem 是 package.yaml 里的一处问题。
type Problem struct {
	Line int    `json:"line"` // 0 表示说不出是哪一行
	Text string `json:"text"`
}

func (p Problem) String() string {
	if p.Line == 0 {
		return p.Text
	}
	return fmt.Sprintf("第 %d 行：%s", p.Line, p.Text)
}

// Problems 是全部问题，一次列完，不用改一处再试一次。
type Problems []Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return File + " 有问题：\n" + strings.Join(lines, "\n")
}
