package legacyappmodel

import "testing"

func TestIACScriptHostFailureReceipts(t *testing.T) {
	for _, tc := range []struct{ value, failure string }{
		{`{"outputter":"nested","data":{"node":"unknown account","node.dc":"other"}}`, "unknown account"},
		{`{"outputter":"nested","data":{"node":""}}`, "执行用户不存在"},
		{`{"outputter":"nested","data":{"node.dc":"other"}}`, ""},
		{`{"node":"account must be in the Administrators group"}`, "account must be in the Administrators group"},
		{`{"node":"error: file unavailable"}`, "error: file unavailable"},
		{`{"node.dc":"error: file unavailable"}`, ""},
		{`{"node":"pending"}`, ""},
	} {
		data, err := decodeDocument([]byte(tc.value))
		if err != nil {
			t.Fatal(err)
		}
		result := iacScriptHostReceipt(data, "node")
		if result.string("hostFailure") != tc.failure || result.string("retcode") != "" {
			t.Fatal(result)
		}
	}
}
