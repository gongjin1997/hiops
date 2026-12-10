package configcenter

import "hiops/internal/keyring"

const encryptedPrefix = keyring.AESValuePrefix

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
