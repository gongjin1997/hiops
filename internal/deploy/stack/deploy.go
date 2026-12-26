package stack

import (
	"hiops/internal/deploy/contract"
)

func selectStackCommand(stack contract.Document, name string) (contract.Document, error) {
	var selected contract.Document
	for _, cmd := range stack.Objects("command") {
		if cmd.String("name") == name {
			if selected != nil {
				return nil, contract.ModelError("堆栈命令名称不唯一")
			}
			selected = cmd
		}
	}
	if selected == nil {
		return nil, contract.ModelError("堆栈不存在指定操作")
	}
	if kind := selected.String("type"); kind != "script" && kind != "config" {
		return nil, contract.ModelError("堆栈操作仅支持登记脚本或配置分发")
	}
	return selected, nil
}
