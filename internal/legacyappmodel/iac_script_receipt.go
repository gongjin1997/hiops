package legacyappmodel

import (
	"context"
	"strings"
)

// Some Salt outputters report a host-scoped error without a process return
// code. Keep it as a transport failure so no exit code is attributed to a script.
func (c *CloudRuntime) lookupIACScriptReceipt(ctx context.Context, host, jid, plugin string) (document, error) {
	entries, err := c.lookupSaltJID(ctx, host, jid, plugin)
	if err != nil {
		return nil, err
	}
	return iacScriptHostReceipt(entries, host), nil
}

func iacScriptHostReceipt(entries document, host string) document {
	if row := objectField(entries, host); row != nil {
		return row
	}
	msg, _ := entries[host].(string)
	if entries.string("outputter") == "nested" {
		data := objectField(entries, "data")
		text, belongs := data[host].(string)
		if !belongs {
			return nil
		}
		msg = text
		if msg == "" {
			msg = "执行用户不存在"
		}
	} else if !strings.Contains(msg, "account must be in the Administrators group") && !strings.Contains(msg, "error:") {
		return nil
	}
	return document{"hostFailure": msg}
}
