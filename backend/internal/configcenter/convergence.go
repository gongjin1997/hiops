package configcenter

import (
	"hiops/internal/keyring"
)

// DecodeConfigRevisionContent returns plaintext UTF-8 content for a config revision row.
func DecodeConfigRevisionContent(fileID, encoding string, raw []byte, credentialKey string) (string, error) {
	if encoding == "utf8" {
		return string(raw), nil
	}
	return keyring.OpenCredential(credentialKey, "config/"+fileID, raw)
}
