package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
)

// EngineeringStepParameters reads the same parameter declarations exposed to the
// model service. Group member parameters are derived from the current records.
func EngineeringStepParameters(ctx context.Context, tx *sql.Tx, app, id string, group bool) ([]string, bool, error) {
	family, identity := modelFamily, "amId"
	if group {
		family, identity = modelGroupFamily, "id"
	}
	doc, err := findDocument(ctx, tx, family, id, identity, app, !group)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	params := doc.objects("stepParams")
	if group {
		if _, hasMembers := doc["amMembers"]; hasMembers {
			params, err = groupParameters(ctx, tx, app, doc)
			if err != nil {
				var invalid modelError
				if !errors.As(err, &invalid) {
					return nil, false, err
				}
				return nil, false, nil
			}
		}
	}
	expected := make([]string, 0, len(params))
	for _, param := range params {
		if name := param.string("name"); name != "" {
			expected = append(expected, name)
		}
	}
	return expected, true, nil
}
