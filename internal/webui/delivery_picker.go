package webui

import "bytes"

// Both file selectors in the released service configuration page fall back
// to the bucket list when their initial path is empty.
func deliveryPicker(data []byte) []byte {
	return bytes.ReplaceAll(data,
		[]byte(`n="obs://".concat(t.sourceBucket,"/")`),
		[]byte(`n=typeof t.sourceBucket==="string"&&t.sourceBucket.trim()?"obs://".concat(t.sourceBucket,"/"):""`))
}
