package contract

// ModelFileSignaturePolicy belongs to the server file registration. Its two
// modes are mutually exclusive. An offline signature covers the raw 32-byte
// SHA-256 digest of the verified file.
type ModelFileSignaturePolicy struct {
	PublicKey string `json:"publicKey,omitempty"`
	Signature string `json:"signature,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	AppKey    string `json:"appKey,omitempty"`
}

// IACFileRule is the exact mapping from an original request to a managed
// file. An environment operator can use the registration only in its own app.
type IACFileRule struct {
	FileName    string                    `json:"fileName,omitempty"`
	Signature   *ModelFileSignaturePolicy `json:"signature,omitempty"`
	Environment string                    `json:"environment"`
	App         string                    `json:"appId"`
	User        string                    `json:"execUser"`
	Source      string                    `json:"sourceType"`
	Reference   string                    `json:"filePath"`
	LocalFile   string                    `json:"localFile,omitempty"`
	Bucket      string                    `json:"bucket,omitempty"`
	Destination string                    `json:"targetPath"`
	Mode        string                    `json:"mode"`
	SHA256      string                    `json:"sha256"`
}

type IACFileRegistry map[string]IACFileRule

type IACScriptRegistry map[string]IACScriptRule
