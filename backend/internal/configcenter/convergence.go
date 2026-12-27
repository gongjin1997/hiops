package configcenter

import (
	"hiops/internal/keyring"
)

// FileSecretOwner binds sealed file contents to the file.
func FileSecretOwner(fileID string) string { return "config/" + fileID }

// ItemSecretOwner binds a sensitive configuration item to its environment and id.
func ItemSecretOwner(env, id string) string { return "config_item/" + env + "/" + id }

// DecodeConfigRevisionContent returns plaintext UTF-8 content for a config revision row.
func DecodeConfigRevisionContent(fileID, encoding string, raw []byte, credentialKey string) (string, error) {
	if encoding == "utf8" {
		return string(raw), nil
	}
	return keyring.OpenCredential(credentialKey, FileSecretOwner(fileID), raw)
}
