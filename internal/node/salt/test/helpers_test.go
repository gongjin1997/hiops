package salt_test

// managedRoot is the managed file root on hosts. It is part of the contract with
// Salt (方案 10.1 第 7 步), so the tests state it instead of reading the package.
const managedRoot = "/opt/hiops/files"

// lowstate mirrors one element of a Salt API request body as it appears on the
// wire. The tests decode requests into their own type so that a change of the
// implementation's internal structs cannot silently change what is asserted.
type lowstate struct {
	Client     string         `json:"client"`
	Function   string         `json:"fun"`
	TargetType string         `json:"tgt_type,omitempty"`
	Target     []string       `json:"tgt,omitempty"`
	Args       []string       `json:"arg,omitempty"`
	Kwargs     map[string]any `json:"kwarg,omitempty"`
	JID        string         `json:"jid,omitempty"`
}
