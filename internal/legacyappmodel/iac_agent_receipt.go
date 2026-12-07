package legacyappmodel

import (
	"encoding/json"
	"strconv"

	"liveops/internal/nodeoperation"
)

// Observe one authenticated native receipt. Only this child's aliases may
// publish values into the parent. Failures can retain an actual process exit code.
func observeNativeIACScript(job, sub document, raw []byte, completed bool) {
	var out nodeoperation.Result
	sub["status"] = "fail"
	if err := json.Unmarshal(raw, &out); err != nil || out.Success != completed {
		setIACLog(sub, "end", "节点脚本回执格式无效")
		return
	}
	result := out.IACScript
	if result == nil {
		// Before a lease, the server itself may cancel a pending assignment.
		msg := "节点尚未确认脚本执行结果"
		if !completed && out.Message != "" {
			msg = out.Message
		}
		setIACLog(sub, "end", msg)
		return
	}
	aliases := objectField(sub, iacScriptOutputBindings)
	names, err := nativeIACScriptNames(aliases)
	if err != nil || !result.ValidFor(job.string("scriptSHA256"), job.string("execUser"), names, out.Success) {
		setIACLog(sub, "end", "节点回执与脚本摘要、账号、输出项或退出状态不符")
		return
	}
	summary := document{"sha256": result.Digest, "execUser": result.User}
	message := out.Message
	if result.ExitCode != nil {
		summary["exitCode"] = *result.ExitCode
		if message == "" {
			message = "脚本退出码 " + strconv.Itoa(*result.ExitCode)
		}
	}
	if message == "" {
		message = "节点未确认脚本成功完成"
	}
	sub["scriptReceipt"] = summary
	if completed {
		outputs := document{}
		for alias, variable := range aliases {
			outputs[alias] = result.Outputs[variable.(string)]
		}
		sub["outputs"], sub["status"] = outputs, "success"
	}
	setIACLog(sub, "end", message)
}
