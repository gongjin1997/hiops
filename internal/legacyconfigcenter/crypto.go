package legacyconfigcenter

import "liveops/internal/legacyobject"

const encryptedPrefix = legacyobject.AESValuePrefix

func encryptPassword(value, key string) any {
	out, err := legacyobject.EncryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
func decryptPassword(value, key string) any {
	out, err := legacyobject.DecryptValue(value, []byte(key))
	if err != nil {
		return nil
	}
	return out
}
