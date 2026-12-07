package configcenter

import "hiops/internal/objectstore"

const encryptedPrefix = objectstore.AESValuePrefix

func encryptPassword(value, key string) any {
	out, err := objectstore.EncryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
func decryptPassword(value, key string) any {
	out, err := objectstore.DecryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
