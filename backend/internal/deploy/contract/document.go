package contract

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
)

var (
	GroupKey = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

	HostParameterRegex = regexp.MustCompile(`^(\$\{(\w+\.)?\w+(\[(\d,)*\d\])?\})+$`)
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

// LockModelWrites makes changes of templates, run groups, components and
// stacks in one environment wait for each other.
func LockModelWrites(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))`)
	return err
}
