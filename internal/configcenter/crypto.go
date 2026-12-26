package configcenter

import "hiops/internal/keyring"

const (
	EncryptedPrefix = encryptedPrefix
	encryptedPrefix = keyring.AESValuePrefix
)
