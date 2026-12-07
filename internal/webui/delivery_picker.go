package webui

import "bytes"

// Both file selectors in the released service configuration page fall back
// to the bucket list when their initial path is empty.
func deliveryPicker(data []byte) []byte {
	return bytes.ReplaceAll(data,
		[]byte(`n="obs://".concat(t.sourceBucket,"/")`),
		[]byte(`n=typeof t.sourceBucket==="string"&&t.sourceBucket.trim()?"obs://".concat(t.sourceBucket,"/"):""`))
}

// Chart data can arrive after the delivery home page has unmounted.
func deliveryHomeChart(data []byte) []byte {
	return bytes.Replace(data,
		[]byte(`d=document.getElementById("contentCharts"),Eb(d)&&Nb(d),f=Rb(d),f.setOption(p)`),
		[]byte(`d=document.getElementById("contentCharts"),d&&(Eb(d)&&Nb(d),f=Rb(d),f.setOption(p))`), 1)
}
