package legacyobject

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

const AESValuePrefix = "AESGCM:"

func valueCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func EncryptValue(clear string, key []byte) (string, error) {
	if clear == "" || strings.HasPrefix(clear, AESValuePrefix) {
		return clear, nil
	}
	g, err := valueCipher(key)
	if err != nil {
		return "", err
	}
	var salt [16]byte
	if _, err = rand.Read(salt[:]); err != nil {
		return "", err
	}
	ciphertext := g.Seal(nil, salt[:g.NonceSize()], []byte(clear), nil)
	return AESValuePrefix + strings.ToUpper(hex.EncodeToString(salt[:])) + ":" + strings.ToUpper(hex.EncodeToString(ciphertext)), nil
}
func DecryptValue(text string, key []byte) (string, error) {
	if strings.HasPrefix(text, SM4ValuePrefix) {
		return "", ErrSM4KeyUnavailable
	}
	if !strings.HasPrefix(text, AESValuePrefix) {
		return text, nil
	}
	left, right, found := strings.Cut(strings.TrimPrefix(text, AESValuePrefix), ":")
	if !found {
		return "", errors.New("密文格式错误")
	}
	g, err := valueCipher(key)
	if err != nil {
		return "", err
	}
	salt, err := hex.DecodeString(left)
	if err != nil || len(salt) < g.NonceSize() {
		return "", errors.New("无效的加密随机数")
	}
	body, err := hex.DecodeString(right)
	if err != nil {
		return "", err
	}
	result, err := g.Open(nil, salt[:g.NonceSize()], body, nil)
	return string(result), err
}
