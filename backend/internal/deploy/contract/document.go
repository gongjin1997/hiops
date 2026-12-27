package contract

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"time"

	"hiops/internal/objectstore"
)

const (
	ComponentTypeGeneral    = "通用"
	ComponentStatusDisabled = "已停用"

	ComponentTemplateFamily = "ops_component_template_t"
)

// Deleted*Family rows were removed through a delete API. Every reader selects
// by family, so the changed family hides a deleted run (with its tasks and
// logs), component or run group while the row stays in its table (D60, D61).
const (
	DeletedComponentFamily         = "dp_component_deleted"
	DeletedComponentTemplateFamily = "ops_component_template_deleted"
	DeletedRunGroupFamily          = "dp_appgroup_deleted"
)

// DeletedMark is merged into a soft-deleted document's payload: who removed it
// and when (D61).
func DeletedMark(actor string, at time.Time) ([]byte, error) {
	return json.Marshal(map[string]string{"deletedAt": at.UTC().Format(time.RFC3339Nano), "deletedBy": actor})
}

// DeletedComponentFamilyOf names the family a live component family moves to
// when it is deleted.
func DeletedComponentFamilyOf(family string) string {
	if family == ComponentTemplateFamily {
		return DeletedComponentTemplateFamily
	}
	return DeletedComponentFamily
}

var (
	GroupKey = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

	HostParameterRegex = regexp.MustCompile(`^(\$\{(\w+\.)?\w+(\[(\d,)*\d\])?\})+$`)
	VariableRegex      = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
	IACFileUserRegex   = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$`)
)

type Document map[string]any

func (d Document) String(key string) string {
	switch v := d[key].(type) {
	case string:
		return v
	case json.Number:
		return string(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func (d Document) Objects(key string) []Document {
	values, _ := d[key].([]any)
	result := make([]Document, len(values))
	for i, value := range values {
		switch obj := value.(type) {
		case map[string]any:
			result[i] = obj
		case Document:
			result[i] = obj
		}
	}
	return result
}

type ModelError string

func (e ModelError) Error() string { return string(e) }

type Service struct {
	DB             *sql.DB
	Store          objectstore.ObjectStore
	KittingKitRoot string
	KittingBucket  string
}

func (s Service) LockWrites(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	err = LockModelWrites(ctx, tx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func UUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func DecodeDocument(raw []byte) (Document, error) {
	var d Document
	err := json.Unmarshal(raw, &d)
	return d, err
}

func LockModelWrites(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))`)
	return err
}
