package keyring_test

import (
	"errors"
	"hiops/internal/keyring"
	"strings"
	"testing"
)

func TestWorkInputEnvelopeRetainsInstallationFormat(t *testing.T) {
	ctx := t.Context()
	credential := strings.Repeat("42", 32)
	const binding = "fixture/work"
	const data = `{"fixture":"synthetic"}`
	old, err := keyring.SealCredential(credential, binding, data)
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := keyring.OpenWorkInput(ctx, nil, credential, binding, append([]byte{1}, old...)); err != nil || opened != data {
		t.Fatal("new opening could not decode the original format", err)
	}
	key, err := keyring.SelectWorkInputKey(ctx, nil, credential)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := key.Seal(binding, data)
	if err != nil || len(sealed) < 2 || sealed[0] != 1 {
		t.Fatal("new envelope lost the installation-key format", err)
	}
	if opened, err := keyring.OpenCredential(credential, binding, sealed[1:]); err != nil || opened != data {
		t.Fatal("original opener could not read the new format", err)
	}
	for _, raw := range [][]byte{nil, {99}} {
		if _, err := keyring.OpenWorkInput(ctx, nil, credential, binding, raw); !errors.Is(err, keyring.ErrWorkInputEnvelope) {
			t.Fatal("accepted a missing or unsupported key mode", err)
		}
	}
}
