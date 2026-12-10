package configcenter

import "hiops/internal/keyring"

const (
	EncryptedPrefix = encryptedPrefix
	encryptedPrefix = keyring.AESValuePrefix
)

func EncryptPassword(value, key string) any { return encryptPassword(value, key) }
func DecryptPassword(value, key string) any { return decryptPassword(value, key) }

func encryptPassword(value, key string) any {
	out, err := keyring.EncryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
func decryptPassword(value, key string) any {
	out, err := keyring.DecryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
