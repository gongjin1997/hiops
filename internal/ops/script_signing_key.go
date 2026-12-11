package ops

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

// NodeScriptSigningKeySchema adds per-node encrypted random signing keys (protected by
// platform CredentialKey outside the database), key rotation metadata, and post-import
// legacy file disablement state (P3-07 audit fix, 方案 3.7).
const NodeScriptSigningKeySchema = `
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_enc bytea;
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_prev_enc bytea;
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_version integer NOT NULL DEFAULT 0;
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_delivered_at timestamptz;
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_rotated_at timestamptz;
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_signing_key_rotate_sig text NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS script_legacy_imported boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS ops_env_script_registry_state(
 project_id text PRIMARY KEY,
 legacy_imported boolean NOT NULL DEFAULT false,
 legacy_imported_at timestamptz
);
`

// effectiveScriptCredentialKey requires an explicitly configured 32-byte hex CredentialKey.
// Ephemeral/random fallback master keys are forbidden because they make persisted per-node
// signing keys permanently unreadable across restarts (Audit Issue 11).
func effectiveScriptCredentialKey(configured string) (string, error) {
	key := strings.TrimSpace(configured)
	if key == "" {
		return "", errors.New("未配置凭据密钥，请配置 security.credential_key_file / HIOPS_SECURITY_CREDENTIAL_KEY_FILE（64 位十六进制）")
	}
	if err := keyring.ValidateCredentialKey(key); err != nil {
		return "", err
	}
	return key, nil
}

func nodeScriptKeyOwner(nodeID string) string {
	return "node-script-signing-key:" + nodeID
}

func nodeScriptPrevKeyOwner(nodeID string) string {
	return "node-script-signing-key-prev:" + nodeID
}

func generateRandomNodeSigningKey() ([]byte, string, error) {
	buf := make([]byte, agentproto.ScriptSigningKeyBytes)
	if _, err := rand.Read(buf); err != nil {
		return nil, "", err
	}
	return buf, hex.EncodeToString(buf), nil
}

// NodeScriptSigningKeyState holds the decrypted per-node signing key and metadata.
type NodeScriptSigningKeyState struct {
	NodeID          string
	KeyVersion      int
	Key             []byte
	PendingDelivery bool
	LegacyImported  bool
}

// NodeScriptKeyRotationResult is returned when an administrator rotates a node's signing key.
type NodeScriptKeyRotationResult struct {
	NodeID     string `json:"nodeId"`
	KeyVersion int    `json:"keyVersion"`
	RotatedAt  string `json:"rotatedAt"`
}

// EnsureNodeScriptSigningKey loads (or lazily generates on first sync) the per-node
// random 32-byte signing key stored encrypted in nodes.script_signing_key_enc.
func EnsureNodeScriptSigningKey(ctx context.Context, db *sql.DB, credentialKey, project, nodeID string) (NodeScriptSigningKeyState, error) {
	var out NodeScriptSigningKeyState
	masterKey, err := effectiveScriptCredentialKey(credentialKey)
	if err != nil {
		return out, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	var (
		enc            []byte
		version        int
		deliveredAt    sql.NullTime
		nodeLegacyDone bool
	)
	err = tx.QueryRowContext(ctx, `SELECT script_signing_key_enc, coalesce(script_signing_key_version,0),
 script_signing_key_delivered_at, coalesce(script_legacy_imported,false)
 FROM node_agents WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL FOR UPDATE`, nodeID, project).
		Scan(&enc, &version, &deliveredAt, &nodeLegacyDone)
	if errors.Is(err, sql.ErrNoRows) {
		return out, &httpx.ReleaseError{Status: 404, Message: "节点不存在或已停用"}
	}
	if err != nil {
		return out, err
	}

	var keyBytes []byte
	var pending bool
	if len(enc) == 0 || version <= 0 {
		var keyHex string
		keyBytes, keyHex, err = generateRandomNodeSigningKey()
		if err != nil {
			return out, err
		}
		sealed, err := keyring.SealCredential(masterKey, nodeScriptKeyOwner(nodeID), keyHex)
		if err != nil {
			return out, err
		}
		version = 1
		pending = true
		if _, err := tx.ExecContext(ctx, `UPDATE node_agents
 SET script_signing_key_enc=$2, script_signing_key_prev_enc=NULL, script_signing_key_version=1,
     script_signing_key_delivered_at=NULL, script_signing_key_rotated_at=now(), script_signing_key_rotate_sig=''
 WHERE id=$1`, nodeID, sealed); err != nil {
			return out, err
		}
	} else {
		keyHex, err := keyring.OpenCredential(masterKey, nodeScriptKeyOwner(nodeID), enc)
		if err != nil {
			return out, err
		}
		keyBytes, err = hex.DecodeString(strings.TrimSpace(keyHex))
		if err != nil || len(keyBytes) != agentproto.ScriptSigningKeyBytes {
			return out, errors.New("节点脚本签名密钥内容无效")
		}
		pending = !deliveredAt.Valid
	}

	envLegacyDone := false
	_ = tx.QueryRowContext(ctx, `SELECT coalesce(legacy_imported,false) FROM ops_env_script_registry_state WHERE project_id=$1`, project).Scan(&envLegacyDone)

	if err := tx.Commit(); err != nil {
		return out, err
	}
	out = NodeScriptSigningKeyState{
		NodeID:          nodeID,
		KeyVersion:      version,
		Key:             keyBytes,
		PendingDelivery: pending,
		LegacyImported:  nodeLegacyDone || envLegacyDone,
	}
	return out, nil
}

// ClaimNodeScriptSigningKey delivers a node's active signing key ONCE over the
// authenticated agent channel, marking script_signing_key_delivered_at atomically.
// Subsequent claims for the same key version return 409 Conflict until rotated.
func ClaimNodeScriptSigningKey(ctx context.Context, db *sql.DB, credentialKey, project, nodeID, tokenHash string) (agentproto.ScriptSigningKeyProvision, error) {
	var out agentproto.ScriptSigningKeyProvision
	masterKey, err := effectiveScriptCredentialKey(credentialKey)
	if err != nil {
		return out, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	var (
		enc         []byte
		version     int
		deliveredAt sql.NullTime
		rotatedAt   sql.NullTime
		rotateSig   string
	)
	err = tx.QueryRowContext(ctx, `SELECT script_signing_key_enc, coalesce(script_signing_key_version,0),
 script_signing_key_delivered_at, script_signing_key_rotated_at, coalesce(script_signing_key_rotate_sig,'')
 FROM node_agents WHERE id=$1 AND project_id=$2 AND token_hash=$3 AND disabled_at IS NULL FOR UPDATE`, nodeID, project, tokenHash).Scan(&enc, &version, &deliveredAt, &rotatedAt, &rotateSig)
	if errors.Is(err, sql.ErrNoRows) {
		return out, &httpx.ReleaseError{Status: 401, Message: "节点身份无效"}
	}
	if err != nil {
		return out, err
	}

	now := time.Now().UTC().Truncate(time.Second)
	var keyHex string
	if len(enc) == 0 || version <= 0 {
		_, keyHex, err = generateRandomNodeSigningKey()
		if err != nil {
			return out, err
		}
		sealed, err := keyring.SealCredential(masterKey, nodeScriptKeyOwner(nodeID), keyHex)
		if err != nil {
			return out, err
		}
		version = 1
		rotateSig = ""
		if _, err := tx.ExecContext(ctx, `UPDATE node_agents
 SET script_signing_key_enc=$2, script_signing_key_prev_enc=NULL, script_signing_key_version=1,
     script_signing_key_delivered_at=now(), script_signing_key_rotated_at=now(), script_signing_key_rotate_sig=''
 WHERE id=$1`, nodeID, sealed); err != nil {
			return out, err
		}
	} else {
		if deliveredAt.Valid {
			return out, &httpx.ReleaseError{Status: 409, Message: "节点脚本签名密钥已下发，如需重新下发请先在平台执行密钥轮换"}
		}
		keyHex, err = keyring.OpenCredential(masterKey, nodeScriptKeyOwner(nodeID), enc)
		if err != nil {
			return out, err
		}
		decoded, decErr := hex.DecodeString(strings.TrimSpace(keyHex))
		if decErr != nil || len(decoded) != agentproto.ScriptSigningKeyBytes {
			return out, errors.New("节点脚本签名密钥内容无效")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_agents
 SET script_signing_key_delivered_at=now(), script_signing_key_rotate_sig='', script_signing_key_prev_enc=NULL
 WHERE id=$1`, nodeID); err != nil {
			return out, err
		}
		if rotatedAt.Valid {
			now = rotatedAt.Time.UTC().Truncate(time.Second)
		}
	}

	if err := tx.Commit(); err != nil {
		return out, err
	}
	return agentproto.ScriptSigningKeyProvision{
		NodeID:           nodeID,
		KeyVersion:       version,
		KeyHex:           strings.ToLower(strings.TrimSpace(keyHex)),
		IssuedAt:         now,
		PrevKeySignature: rotateSig,
	}, nil
}

// RotateNodeScriptSigningKey generates a brand-new random 32-byte signing key for one node,
// chains it via HMAC with the node's last delivered key, marks it pending one-time delivery,
// and writes the environment audit record inside the same transaction when actorID is provided.
func RotateNodeScriptSigningKey(ctx context.Context, db *sql.DB, credentialKey, project, nodeID string, actorID ...string) (NodeScriptKeyRotationResult, error) {
	var out NodeScriptKeyRotationResult
	masterKey, err := effectiveScriptCredentialKey(credentialKey)
	if err != nil {
		return out, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	var (
		enc         []byte
		prevEnc     []byte
		version     int
		deliveredAt sql.NullTime
	)
	err = tx.QueryRowContext(ctx, `SELECT script_signing_key_enc, script_signing_key_prev_enc,
 coalesce(script_signing_key_version,0), script_signing_key_delivered_at
 FROM node_agents WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL FOR UPDATE`, nodeID, project).
		Scan(&enc, &prevEnc, &version, &deliveredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, &httpx.ReleaseError{Status: 404, Message: "节点不存在或已停用"}
	}
	if err != nil {
		return out, err
	}

	// Determine the signing key currently held on the node (if any) so the node can
	// verify the rotation chain when claiming the new key.
	var anchorKey []byte
	var nextPrevEnc []byte
	if deliveredAt.Valid && len(enc) > 0 {
		oldHex, oerr := keyring.OpenCredential(masterKey, nodeScriptKeyOwner(nodeID), enc)
		if oerr != nil {
			return out, oerr
		}
		decoded, derr := hex.DecodeString(strings.TrimSpace(oldHex))
		if derr != nil || len(decoded) != agentproto.ScriptSigningKeyBytes {
			return out, errors.New("现有节点脚本签名密钥无效，无法轮换")
		}
		anchorKey = decoded
		nextPrevEnc, err = keyring.SealCredential(masterKey, nodeScriptPrevKeyOwner(nodeID), oldHex)
		if err != nil {
			return out, err
		}
	} else if !deliveredAt.Valid && len(prevEnc) > 0 {
		// Previous rotation was not yet claimed; node still holds prevEnc.
		oldHex, oerr := keyring.OpenCredential(masterKey, nodeScriptPrevKeyOwner(nodeID), prevEnc)
		if oerr != nil {
			return out, oerr
		}
		decoded, derr := hex.DecodeString(strings.TrimSpace(oldHex))
		if derr != nil || len(decoded) != agentproto.ScriptSigningKeyBytes {
			return out, errors.New("节点前序脚本签名密钥无效，无法轮换")
		}
		anchorKey = decoded
		nextPrevEnc = prevEnc
	}

	newKey, newHex, err := generateRandomNodeSigningKey()
	if err != nil {
		return out, err
	}
	newEnc, err := keyring.SealCredential(masterKey, nodeScriptKeyOwner(nodeID), newHex)
	if err != nil {
		return out, err
	}
	nextVersion := version + 1
	if nextVersion < 1 {
		nextVersion = 1
	}
	rotateSig := ""
	if len(anchorKey) == agentproto.ScriptSigningKeyBytes {
		if nextVersion < 2 {
			nextVersion = 2
		}
		rotateSig, err = agentproto.SignScriptKeyRotation(nodeID, nextVersion, newKey, anchorKey)
		if err != nil {
			return out, err
		}
	}
	var rotatedAt time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE node_agents
 SET script_signing_key_enc=$2, script_signing_key_prev_enc=$3, script_signing_key_version=$4,
     script_signing_key_delivered_at=NULL, script_signing_key_rotated_at=now(), script_signing_key_rotate_sig=$5
 WHERE id=$1 RETURNING script_signing_key_rotated_at`, nodeID, newEnc, nextPrevEnc, nextVersion, rotateSig).Scan(&rotatedAt); err != nil {
		return out, err
	}
	actor := "system"
	if len(actorID) > 0 && strings.TrimSpace(actorID[0]) != "" {
		actor = strings.TrimSpace(actorID[0])
	}
	if err := audit.RecordEnvSimple(ctx, tx, project, actor, "ops.script.rotate_node_key", nodeID); err != nil {
		return out, fmt.Errorf("记录节点脚本密钥轮换审计失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	return NodeScriptKeyRotationResult{
		NodeID:     nodeID,
		KeyVersion: nextVersion,
		RotatedAt:  rotatedAt.UTC().Format(time.RFC3339),
	}, nil
}

// MarkLegacyScriptsImportedTx records that an environment has completed importing
// legacy host-local script registration files, causing nodes in the environment to
// stop reading local OperationsFile / IACOperationsFile once synced.
func MarkLegacyScriptsImportedTx(ctx context.Context, tx *sql.Tx, project string) error {
	project = strings.TrimSpace(project)
	if project == "" {
		return nil
	}
	var hasStateTable bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_env_script_registry_state') IS NOT NULL`).Scan(&hasStateTable); err != nil || !hasStateTable {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_env_script_registry_state(project_id, legacy_imported, legacy_imported_at)
 VALUES($1, true, now())
 ON CONFLICT (project_id) DO UPDATE SET legacy_imported=true, legacy_imported_at=now()`, project); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE node_agents SET script_legacy_imported=true WHERE project_id=$1`, project)
	return err
}

// RotateNodeScriptSigningKey rotates one node's script registry signing key using the service's control DB and CredentialKey.
func (s *Service) RotateNodeScriptSigningKey(ctx context.Context, project, nodeID string, actorID ...string) (NodeScriptKeyRotationResult, error) {
	return RotateNodeScriptSigningKey(ctx, s.controlDB(), s.CredentialKey, project, nodeID, actorID...)
}
