package artifact

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"hiops/internal/keyring"
)

// Configuration files are private even while waiting for publication. Their
// storage keys are hashes of the ciphertext. They never share public blocks.
const Configuration = "configuration"
const ContainerManifest = "container-manifest"
const maxStoredBytes = BlockBytes + 512 // keyring envelope, independent of file length

// FileKeyOwner binds a wrapped data key to one environment and file. Rotation
// only rewraps the data key. Immutable MinIO versions stay untouched.
func FileKeyOwner(scope, id string) string { return "artifact/" + scope + "/" + id }

func (s Store) makeKey(o Owner, id string) ([]byte, error) {
	if o.Purpose != Configuration && o.Purpose != ContainerManifest {
		return nil, nil
	}
	if o.Env == "" {
		return nil, ErrInvalid
	}
	var key [32]byte
	_, _ = rand.Read(key[:])
	defer clear(key[:])
	data, err := keyring.SealBytes(s.Key, FileKeyOwner(o.Env, id), key[:])
	if err != nil {
		return nil, errors.Join(ErrStorage, err)
	}
	return data, nil
}

type fileCipher struct {
	key   *keyring.Keyring
	owner string
}

func unwrap(credential, scope, id string, wrapped []byte) (*fileCipher, error) {
	if wrapped == nil {
		return nil, nil
	}
	owner := FileKeyOwner(scope, id)
	raw, err := keyring.OpenBytes(credential, owner, wrapped)
	defer clear(raw)
	if err != nil || len(raw) != 32 {
		return nil, ErrIntegrity
	}
	key, err := keyring.New("data", map[string]string{"data": hex.EncodeToString(raw)})
	if err != nil {
		return nil, ErrIntegrity
	}
	return &fileCipher{key, owner}, nil
}

func (f *fileCipher) part(index int64) string  { return fmt.Sprintf("%s/part/%d", f.owner, index) }
func (f *fileCipher) tail(offset int64) string { return fmt.Sprintf("%s/tail/%d", f.owner, offset) }

// Preserve an incomplete UTF-8 character securely, including between restarts.
func (u *Upload) advancePrivate(f *fileCipher, data []byte, last bool) error {
	if f != nil && len(u.tail) > 0 {
		var err error
		u.tail, err = f.key.Open(f.tail(u.Size), u.tail)
		if err != nil || len(u.tail) < 1 || len(u.tail) > 3 {
			return ErrIntegrity
		}
	}
	if err := u.advance(data, last); err != nil {
		return err
	}
	if f != nil && len(u.tail) > 0 {
		u.tail = f.key.Seal(f.tail(u.Size), u.tail)
	}
	return nil
}
