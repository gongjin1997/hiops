package objectstore

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
)

const (
	WorkInputInstallationKey byte = 1
	workInputEnvironmentKey  byte = 2
)

var ErrWorkInputEnvelope = errors.New("作业输入密文格式无效")

// WorkInputKeyReader reads the environment's key inside its business schema.
type WorkInputKeyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type WorkInputKey struct {
	mode byte
	key  string
}

// SelectWorkInputKey uses the configured installation key when present and
// otherwise uses the persistent key from the environment's migration 74.
func SelectWorkInputKey(ctx context.Context, db WorkInputKeyReader, credentialKey string) (WorkInputKey, error) {
	mode := WorkInputInstallationKey
	if credentialKey == "" {
		mode = workInputEnvironmentKey
	}
	return readWorkInputKey(ctx, db, credentialKey, mode)
}

func readWorkInputKey(ctx context.Context, db WorkInputKeyReader, credentialKey string, mode byte) (WorkInputKey, error) {
	switch mode {
	case WorkInputInstallationKey:
		return WorkInputKey{mode: mode, key: credentialKey}, nil
	case workInputEnvironmentKey:
		var key string
		err := db.QueryRowContext(ctx, "SELECT encode(material,'hex') FROM "+store.LegacyTablePrefix+"engineering_snapshot_key WHERE singleton").Scan(&key)
		return WorkInputKey{mode: mode, key: key}, err
	default:
		return WorkInputKey{}, ErrWorkInputEnvelope
	}
}

// Seal prefixes the authenticated credential ciphertext with its key mode.
func (key WorkInputKey) Seal(binding, value string) ([]byte, error) {
	raw, err := SealCredential(key.key, binding, value)
	if err != nil {
		return nil, err
	}
	return append([]byte{key.mode}, raw...), nil
}

// OpenWorkInput uses the stored key mode so environment-key records remain
// readable after an installation key is configured.
func OpenWorkInput(ctx context.Context, db WorkInputKeyReader, credentialKey, binding string, raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", ErrWorkInputEnvelope
	}
	key, err := readWorkInputKey(ctx, db, credentialKey, raw[0])
	if err != nil {
		return "", err
	}
	return OpenCredential(key.key, binding, raw[1:])
}
