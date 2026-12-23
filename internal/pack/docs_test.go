package pack

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// 文档和程序对得上：每个字段、每个变量都写到了，例子都能通过检查。
func TestDocs(t *testing.T) {
	data, err := os.ReadFile("../../docs/安装包格式.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	for _, v := range []any{Spec{}, Requires{}, Role{}, Param{}, Step{}, Output{}} {
		for i, typ := 0, reflect.TypeOf(v); i < typ.NumField(); i++ {
			if tag := typ.Field(i).Tag.Get("yaml"); !strings.Contains(doc, "| `"+tag+"` |") {
				t.Errorf("%s 的字段 %s 没有写进文档", typ.Name(), tag)
			}
		}
	}
	for _, name := range append(Builtins(&Spec{}), types...) {
		if !strings.Contains(doc, "`"+name+"`") {
			t.Errorf("%s 没有写进文档", name)
		}
	}
	known := map[string]bool{}
	for _, name := range Builtins(&Spec{}) {
		known[name] = true
	}
	for _, name := range regexp.MustCompile("HIOPS_[A-Z]+(_[A-Z]+)*").FindAllString(doc, -1) {
		if !known[name] && !strings.HasPrefix(name, "HIOPS_HOSTS") && !strings.HasPrefix(name, "HIOPS_FIRST") {
			t.Errorf("文档里的 %s 程序不认识", name)
		}
	}
	examples := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(doc, -1)
	if len(examples) < 5 {
		t.Fatal("没找到例子", len(examples))
	}
	for _, m := range examples {
		text := m[1]
		if !strings.HasPrefix(text, "name:") { // 只写了一段的，补成完整的再查
			text = "name: example\nversion: 1.0.0\n" + text
			if !strings.Contains(text, "\ninstall:") {
				text += "\ninstall: [{name: 装, run: ./install.sh}]\n"
			}
		}
		if _, err := Parse([]byte(text)); err != nil {
			t.Errorf("%v\n%s", err, text)
		}
	}
}
