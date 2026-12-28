package envapi

import (
	"hiops/internal/openapi"
	"hiops/internal/sheet"
)

// Contract 登记一组接口的请求和响应结构。
type Contract struct {
	Name    string
	Schemas map[string]any
	Ops     map[string]openapi.OperationOverride
	types   *openapi.Reflector
}

// NewContract 按 Go 类型生成结构。请求和响应都不接受没写明的字段。
func NewContract(name string, models ...any) Contract {
	c := Contract{Name: name, Schemas: map[string]any{}, Ops: map[string]openapi.OperationOverride{}}
	c.types = openapi.NewReflector(c.Schemas)
	for _, model := range models {
		c.types.Schema(model)
	}
	return c
}

// Schema 返回一个结构和它的字段表，用来补充反射拿不到的约束。
func (c Contract) Schema(name string) (schema, properties map[string]any) {
	schema = c.Schemas[name].(map[string]any)
	return schema, schema["properties"].(map[string]any)
}

// Sheets 补全一类记录导入导出接口的说明，接口由 API.Exports 注册。
func (c Contract) Sheets(path, label string) {
	base := "/environments/{environment}" + path
	file := []string{sheet.MediaType}
	c.Ops["POST "+base+"/export"] = openapi.OperationOverride{SuccessStatus: "200", RequestBodyOptional: true, SuccessMediaTypes: file,
		Description: "把" + label + "导出成 xlsx。传 ids 时只导出这些，省略时导出全部。导出的文件改完可以直接再导入；灰色表头的列只供查看。"}
	c.Ops["GET "+base+"/import-template"] = openapi.OperationOverride{SuccessMediaTypes: file,
		Description: "下载" + label + "的空表：带表头、下拉和填写说明，可选值取自当前环境。"}
	c.Ops["POST "+base+"/import"] = openapi.OperationOverride{SuccessStatus: "200",
		Description: "导入" + label + "。不带 previewId 时只预览：逐行检查，返回会新增、修改哪些和要改的地方，数据不变。没有出错的行时返回 previewId，带上它和同一份文件再请求一次才写入。" +
			"有一行出错整份都不写入；预览之后数据有变化返回 409。有编号的按编号认记录，没有的按名称认；空着的格子不改，填减号是清空。"}
}

// Register 交给接口文档。
func (c Contract) Register() {
	openapi.RegisterFragment(openapi.Fragment{Name: c.Name, Schemas: c.Schemas, Reflected: c.types, Operations: c.Ops})
}
