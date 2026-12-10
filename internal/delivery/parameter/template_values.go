package parameter

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
)

const templateSpecificationOrder = " ORDER BY service_name,template_match,parameter_name,id"
const templateServiceParametersWhere = " WHERE version_tag='last' AND parameter_type='service' AND appid=$1"
const templateServiceParametersOrder = " ORDER BY last_updated_time DESC NULLS LAST,id"

type templateParameterSelection struct {
	specificationNames map[string][]string
	serviceIDs         []string
}

type TemplateParameterIndex struct {
	app       string
	byMapping map[string]*templateParameterSelection
}

// Index the original keys before filtering by template. Read values only after
// choosing a mapping, so a competing row can reserve a key using its name alone.
func ReadTemplateParameterIndex(ctx context.Context, tx *sql.Tx, app string) (TemplateParameterIndex, error) {
	index := TemplateParameterIndex{app: app, byMapping: map[string]*templateParameterSelection{}}
	seen := map[string]bool{}
	claim := func(mapping sql.NullString, name string) bool {
		prefix := mapping.String
		if !mapping.Valid {
			// Java's formatter renders a null argument as the string "null".
			prefix = "null"
		}
		key := ServiceParameterDedupKey(prefix, name)
		if seen[key] {
			return false
		}
		seen[key] = true
		return mapping.Valid && hasTemplateParameterMapping(mapping.String)
	}
	selectMapping := func(mapping string) *templateParameterSelection {
		key := TemplateMappingFold(mapping)
		entries := index.byMapping[key]
		if entries == nil {
			entries = &templateParameterSelection{}
			index.byMapping[key] = entries
		}
		return entries
	}
	err := scanTemplateParameterKeys(ctx, tx, "SELECT id,template_match,parameter_name FROM "+specification.Table+" WHERE app_id=$1"+templateSpecificationOrder,
		app, func(id string, mapping sql.NullString, parameter string) {
			var names []string
			for _, suffix := range specification.ParameterSuffixes {
				name := specification.ParameterName(parameter, suffix)
				if claim(mapping, name) {
					names = append(names, name)
				}
			}
			if len(names) == 0 {
				return
			}
			entries := selectMapping(mapping.String)
			if entries.specificationNames == nil {
				entries.specificationNames = map[string][]string{}
			}
			entries.specificationNames[id] = names
		})
	if err != nil {
		return index, err
	}
	err = scanTemplateParameterKeys(ctx, tx, "SELECT id,mapping,key_name FROM "+parameterTable+templateServiceParametersWhere+templateServiceParametersOrder,
		app, func(id string, mapping sql.NullString, name string) {
			if claim(mapping, name) {
				entries := selectMapping(mapping.String)
				entries.serviceIDs = append(entries.serviceIDs, id)
			}
		})
	return index, err
}

func scanTemplateParameterKeys(ctx context.Context, tx *sql.Tx, query, app string, visit func(string, sql.NullString, string)) error {
	rows, err := tx.QueryContext(ctx, query, app)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var mapping sql.NullString
		if err := rows.Scan(&id, &mapping, &name); err != nil {
			return err
		}
		visit(id, mapping, name)
	}
	return rows.Err()
}

func (index TemplateParameterIndex) Parameters(ctx context.Context, tx *sql.Tx, mapping string) ([]wire.Object, error) {
	return index.readSelection(ctx, tx, index.byMapping[TemplateMappingFold(mapping)])
}

func (index TemplateParameterIndex) readSelection(ctx context.Context, tx *sql.Tx, selection *templateParameterSelection) ([]wire.Object, error) {
	parameters := []wire.Object{}
	if selection == nil {
		return parameters, nil
	}
	if len(selection.specificationNames) > 0 {
		ids := make([]string, 0, len(selection.specificationNames))
		for id := range selection.specificationNames {
			ids = append(ids, id)
		}
		specs, err := specification.Rows(ctx, tx, " WHERE app_id=$1 AND id=ANY($2)"+templateSpecificationOrder, index.app, pq.Array(ids))
		if err != nil {
			return nil, err
		}
		for _, row := range specs {
			for _, spec := range row.Parameters() {
				name := wire.Str(spec["specParameterName"])
				if slices.Contains(selection.specificationNames[row.ID], name) {
					parameters = append(parameters, wire.Object{"keyName": name, "keyValue": spec["specParameterValue"], "appid": spec["appId"], "mapping": spec["templateMatch"]})
				}
			}
		}
	}
	if len(selection.serviceIDs) == 0 {
		return parameters, nil
	}
	fields := []wire.PreparationField{
		{Column: "key_name", Key: "keyName"}, {Column: "key_value", Key: "keyValue"},
		{Column: "encrypt_tag", Key: "encryptTag"}, {Column: "appid", Key: "appid"},
		{Column: "mapping", Key: "mapping"},
	}
	services, err := preparation.Rows(ctx, tx, fields, parameterTable, templateServiceParametersWhere+" AND id=ANY($2)"+templateServiceParametersOrder, index.app, pq.Array(selection.serviceIDs))
	if err != nil {
		return nil, err
	}
	return append(parameters, services...), nil
}

// CaptureTemplateServiceParameters reads the selections for one authorized
// application inside the caller's transaction, keyed by the requested mappings.
// Each member keeps the original storage representation for later validation.
func CaptureTemplateServiceParameters(ctx context.Context, tx *sql.Tx, app string, mappings []string) (map[string]wire.TemplateServiceSnapshot, error) {
	captured := make(map[string]wire.TemplateServiceSnapshot, len(mappings))
	byMapping := make(map[string]wire.TemplateServiceSnapshot, len(mappings))
	for _, mapping := range mappings {
		captured[mapping] = wire.TemplateServiceSnapshot{}
		if hasTemplateParameterMapping(mapping) {
			byMapping[TemplateMappingFold(mapping)] = wire.TemplateServiceSnapshot{}
		}
	}
	if len(byMapping) == 0 {
		return captured, nil
	}
	index, err := ReadTemplateParameterIndex(ctx, tx, app)
	if err != nil {
		return nil, err
	}
	selection := templateParameterSelection{specificationNames: map[string][]string{}}
	for mapping := range byMapping {
		if entries := index.byMapping[mapping]; entries != nil {
			maps.Copy(selection.specificationNames, entries.specificationNames)
			selection.serviceIDs = append(selection.serviceIDs, entries.serviceIDs...)
		}
	}
	rows, err := index.readSelection(ctx, tx, &selection)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		entry := wire.TemplateServiceSnapshotEntry{Name: wire.Str(row["keyName"]), Mapping: wire.Str(row["mapping"]), StoredValue: wire.Str(row["keyValue"])}
		if rawTag, exists := row["encryptTag"]; exists {
			tag := wire.Str(rawTag)
			entry.EncryptTag = &tag
		}
		folded := TemplateMappingFold(entry.Mapping)
		if snapshot, requested := byMapping[folded]; requested {
			byMapping[folded] = append(snapshot, entry)
		}
	}
	for mapping := range captured {
		if snapshot, requested := byMapping[TemplateMappingFold(mapping)]; requested {
			captured[mapping] = snapshot
		}
	}
	return captured, nil
}

// ResolveTemplateServiceParameters decodes the selected values for the worker
// with their original ciphertext scopes and preserves their order and sensitivity.
func ResolveTemplateServiceParameters(snapshot wire.TemplateServiceSnapshot, credential string) ([]wire.NamedTemplateValue, error) {
	values := make([]wire.NamedTemplateValue, 0, len(snapshot))
	for _, entry := range snapshot {
		value := wire.TemplateValue{Value: entry.StoredValue}
		if entry.EncryptTag != nil {
			var err error
			value, err = templateValueFromStorage(entry.StoredValue, *entry.EncryptTag, serviceParameterCipherScope(entry.Mapping, entry.Name), credential)
			if err != nil {
				return values, err
			}
		}
		values = append(values, wire.NamedTemplateValue{Name: entry.Name, TemplateValue: value})
	}
	return values, nil
}

func hasTemplateParameterMapping(mapping string) bool {
	return strings.TrimFunc(mapping, func(r rune) bool { return r <= ' ' }) != ""
}

// ReadTemplateValues selects specification and service values by the imported
// template's mapping, and globals by the environment's own application ID.
func ReadTemplateValues(ctx context.Context, tx *sql.Tx, app, mapping, credential string) (wire.TemplateValues, error) {
	values := wire.TemplateValues{Service: map[string]wire.TemplateValue{}, Global: map[string]wire.TemplateValue{}}
	captured, err := CaptureTemplateServiceParameters(ctx, tx, app, []string{mapping})
	if err != nil {
		return values, err
	}
	services, err := ResolveTemplateServiceParameters(captured[mapping], credential)
	for _, service := range services {
		values.Service[service.Name] = service.TemplateValue
	}
	if err != nil {
		return values, err
	}
	values.Global, err = ReadTemplateGlobalValues(ctx, tx, app, credential)
	return values, err
}

// ReadTemplateGlobalValues reads the current local global values for IaC validation.
func ReadTemplateGlobalValues(ctx context.Context, tx *sql.Tx, app, credential string) (map[string]wire.TemplateValue, error) {
	values := map[string]wire.TemplateValue{}
	globals, err := preparation.Rows(ctx, tx, parameterFields, parameterTable, ` WHERE version_tag='last' AND parameter_type='global' AND appid=$1 ORDER BY last_updated_time DESC NULLS LAST,id`, app)
	if err != nil {
		return values, err
	}
	for _, p := range globals {
		key := wire.Str(p["keyName"])
		if _, exists := values[key]; exists {
			continue
		}
		value, err := visibleTemplateValue(p, parameterCipherScope("global", p), credential)
		if err != nil {
			return values, err
		}
		values[key] = value
	}
	return values, nil
}

// ReadDeploymentGlobalDefaults opens only values requested by this template.
// The original list matches a normalized key, the earliest raw spelling wins.
// Within a raw spelling, use its current version's latest update.
func ReadDeploymentGlobalDefaults(ctx context.Context, tx *sql.Tx, app string, names []string, credential string, authorizeSensitive func() error) (map[string]wire.TemplateValue, error) {
	values := make(map[string]wire.TemplateValue)
	if len(names) == 0 {
		return values, nil
	}
	const read = `SELECT DISTINCT ON (translate(key_name,'.-','__') COLLATE "C")
 key_name,key_value,coalesce(encrypt_tag,'')
 FROM legacy_deploy_parameter_version
 WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND key_value IS NOT NULL
 AND translate(key_name,'.-','__') COLLATE "C" =ANY($2::text[])
 ORDER BY translate(key_name,'.-','__') COLLATE "C",key_name COLLATE "C",last_updated_time DESC NULLS LAST,id`
	rows, err := tx.QueryContext(ctx, read, app, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type storedDefault struct{ key, raw, tag string }
	var selected []storedDefault
	var sensitive bool
	for rows.Next() {
		var row storedDefault
		if err := rows.Scan(&row.key, &row.raw, &row.tag); err != nil {
			return nil, err
		}
		sensitive = sensitive || wire.ParameterValueSensitive(row.raw, row.tag)
		selected = append(selected, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if sensitive {
		if authorizeSensitive == nil {
			return nil, errors.New("读取受保护的全局默认值需要本环境解密权限")
		}
		if err := authorizeSensitive(); err != nil {
			return nil, err
		}
	}
	for _, row := range selected {
		value, err := templateValueFromStorage(row.raw, row.tag, app+"/"+row.key, credential)
		if err != nil {
			return nil, err
		}
		values[row.key] = value
	}
	return values, nil
}

func visibleTemplateValue(p wire.Object, scope, credential string) (wire.TemplateValue, error) {
	raw := wire.Str(p["keyValue"])
	encryptTag, fromParameterTable := p["encryptTag"]
	if !fromParameterTable {
		return wire.TemplateValue{Value: raw}, nil
	}
	return templateValueFromStorage(raw, wire.Str(encryptTag), scope, credential)
}

func templateValueFromStorage(raw, tag, scope, credential string) (wire.TemplateValue, error) {
	value, problem := wire.VisibleParameterValue(raw, tag, scope, credential, true)
	if problem != "" {
		return wire.TemplateValue{}, errors.New(problem)
	}
	return wire.TemplateValue{Value: value, Sensitive: wire.ParameterValueSensitive(raw, tag)}, nil
}
