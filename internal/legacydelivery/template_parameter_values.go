package legacydelivery

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"
)

type TemplateValue struct {
	Value     string
	Sensitive bool
}
type TemplateValues struct{ Service, Global map[string]TemplateValue }

// NamedTemplateValue retains a parameter's original name in an ordered list.
type NamedTemplateValue struct {
	Name string
	TemplateValue
}

// TemplateServiceSnapshot is the selected mapping's serviceConfig in source order.
// Seal it before persisting it in a worker's queue.
type TemplateServiceSnapshot []TemplateServiceSnapshotEntry

type TemplateServiceSnapshotEntry struct {
	Name        string  `json:"name"`
	Mapping     string  `json:"mapping"`
	StoredValue string  `json:"storedValue"`
	EncryptTag  *string `json:"encryptTag,omitempty"` // nil identifies a specification value.
}

const templateSpecificationOrder = " ORDER BY service_name,template_match,parameter_name,id"
const templateServiceParametersWhere = " WHERE version_tag='last' AND parameter_type='service' AND appid=$1"
const templateServiceParametersOrder = " ORDER BY last_updated_time DESC NULLS LAST,id"

type templateParameterSelection struct {
	specificationNames map[string][]string
	serviceIDs         []string
}

type templateParameterIndex struct {
	app       string
	byMapping map[string]*templateParameterSelection
}

// Index the original keys before filtering by template. Read values only after
// choosing a mapping, so a competing row can reserve a key using its name alone.
func readTemplateParameterIndex(ctx context.Context, tx *sql.Tx, app string) (templateParameterIndex, error) {
	index := templateParameterIndex{app: app, byMapping: map[string]*templateParameterSelection{}}
	seen := map[string]bool{}
	claim := func(mapping sql.NullString, name string) bool {
		prefix := mapping.String
		if !mapping.Valid {
			// Java's formatter renders a null argument as the string "null".
			prefix = "null"
		}
		key := serviceParameterDedupKey(prefix, name)
		if seen[key] {
			return false
		}
		seen[key] = true
		return mapping.Valid && hasTemplateParameterMapping(mapping.String)
	}
	selectMapping := func(mapping string) *templateParameterSelection {
		key := templateMappingFold(mapping)
		entries := index.byMapping[key]
		if entries == nil {
			entries = &templateParameterSelection{}
			index.byMapping[key] = entries
		}
		return entries
	}
	err := scanTemplateParameterKeys(ctx, tx, "SELECT id,template_match,parameter_name FROM "+specificationTable+" WHERE app_id=$1"+templateSpecificationOrder,
		app, func(id string, mapping sql.NullString, parameter string) {
			var names []string
			for _, suffix := range specificationParameterSuffixes {
				name := specificationParameterName(parameter, suffix)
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

func (index templateParameterIndex) parameters(ctx context.Context, tx *sql.Tx, mapping string) ([]object, error) {
	return index.readSelection(ctx, tx, index.byMapping[templateMappingFold(mapping)])
}

func (index templateParameterIndex) readSelection(ctx context.Context, tx *sql.Tx, selection *templateParameterSelection) ([]object, error) {
	parameters := []object{}
	if selection == nil {
		return parameters, nil
	}
	if len(selection.specificationNames) > 0 {
		ids := make([]string, 0, len(selection.specificationNames))
		for id := range selection.specificationNames {
			ids = append(ids, id)
		}
		specs, err := specificationRows(ctx, tx, " WHERE app_id=$1 AND id=ANY($2)"+templateSpecificationOrder, index.app, pq.Array(ids))
		if err != nil {
			return nil, err
		}
		for _, row := range specs {
			for _, spec := range row.parameters() {
				name := str(spec["specParameterName"])
				if slices.Contains(selection.specificationNames[row.id], name) {
					parameters = append(parameters, object{"keyName": name, "keyValue": spec["specParameterValue"], "appid": spec["appId"], "mapping": spec["templateMatch"]})
				}
			}
		}
	}
	if len(selection.serviceIDs) == 0 {
		return parameters, nil
	}
	fields := []preparationField{{"key_name", "keyName"}, {"key_value", "keyValue"}, {"encrypt_tag", "encryptTag"}, {"appid", "appid"}, {"mapping", "mapping"}}
	services, err := prepRows(ctx, tx, fields, parameterTable, templateServiceParametersWhere+" AND id=ANY($2)"+templateServiceParametersOrder, index.app, pq.Array(selection.serviceIDs))
	if err != nil {
		return nil, err
	}
	return append(parameters, services...), nil
}

// CaptureTemplateServiceParameters reads the selections for one authorized
// application inside the caller's transaction, keyed by the requested mappings.
// Each member keeps the original storage representation for later validation.
func CaptureTemplateServiceParameters(ctx context.Context, tx *sql.Tx, app string, mappings []string) (map[string]TemplateServiceSnapshot, error) {
	captured := make(map[string]TemplateServiceSnapshot, len(mappings))
	byMapping := make(map[string]TemplateServiceSnapshot, len(mappings))
	for _, mapping := range mappings {
		captured[mapping] = TemplateServiceSnapshot{}
		if hasTemplateParameterMapping(mapping) {
			byMapping[templateMappingFold(mapping)] = TemplateServiceSnapshot{}
		}
	}
	if len(byMapping) == 0 {
		return captured, nil
	}
	index, err := readTemplateParameterIndex(ctx, tx, app)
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
		entry := TemplateServiceSnapshotEntry{Name: str(row["keyName"]), Mapping: str(row["mapping"]), StoredValue: str(row["keyValue"])}
		if rawTag, exists := row["encryptTag"]; exists {
			tag := str(rawTag)
			entry.EncryptTag = &tag
		}
		folded := templateMappingFold(entry.Mapping)
		if snapshot, requested := byMapping[folded]; requested {
			byMapping[folded] = append(snapshot, entry)
		}
	}
	for mapping := range captured {
		if snapshot, requested := byMapping[templateMappingFold(mapping)]; requested {
			captured[mapping] = snapshot
		}
	}
	return captured, nil
}

// ResolveTemplateServiceParameters decodes the selected values for the worker
// with their original ciphertext scopes and preserves their order and sensitivity.
func ResolveTemplateServiceParameters(snapshot TemplateServiceSnapshot, credential string) ([]NamedTemplateValue, error) {
	values := make([]NamedTemplateValue, 0, len(snapshot))
	for _, entry := range snapshot {
		value := TemplateValue{Value: entry.StoredValue}
		if entry.EncryptTag != nil {
			var err error
			value, err = templateValueFromStorage(entry.StoredValue, *entry.EncryptTag, serviceParameterCipherScope(entry.Mapping, entry.Name), credential)
			if err != nil {
				return values, err
			}
		}
		values = append(values, NamedTemplateValue{Name: entry.Name, TemplateValue: value})
	}
	return values, nil
}

func hasTemplateParameterMapping(mapping string) bool {
	return strings.TrimFunc(mapping, func(r rune) bool { return r <= ' ' }) != ""
}

// ReadTemplateValues selects specification and service values by the imported
// template's mapping, and globals by the environment's own application ID.
func ReadTemplateValues(ctx context.Context, tx *sql.Tx, app, mapping, credential string) (TemplateValues, error) {
	values := TemplateValues{Service: map[string]TemplateValue{}, Global: map[string]TemplateValue{}}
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
func ReadTemplateGlobalValues(ctx context.Context, tx *sql.Tx, app, credential string) (map[string]TemplateValue, error) {
	values := map[string]TemplateValue{}
	globals, err := prepRows(ctx, tx, parameterFields, parameterTable, ` WHERE version_tag='last' AND parameter_type='global' AND appid=$1 ORDER BY last_updated_time DESC NULLS LAST,id`, app)
	if err != nil {
		return values, err
	}
	for _, p := range globals {
		key := str(p["keyName"])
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
func ReadDeploymentGlobalDefaults(ctx context.Context, tx *sql.Tx, app string, names []string, credential string, authorizeSensitive func() error) (map[string]TemplateValue, error) {
	values := make(map[string]TemplateValue)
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
		sensitive = sensitive || parameterValueSensitive(row.raw, row.tag)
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

func visibleTemplateValue(p object, scope, credential string) (TemplateValue, error) {
	raw := str(p["keyValue"])
	encryptTag, fromParameterTable := p["encryptTag"]
	if !fromParameterTable {
		return TemplateValue{Value: raw}, nil
	}
	return templateValueFromStorage(raw, str(encryptTag), scope, credential)
}

func templateValueFromStorage(raw, tag, scope, credential string) (TemplateValue, error) {
	value, problem := visibleParameterValue(raw, tag, scope, credential, true)
	if problem != "" {
		return TemplateValue{}, errors.New(problem)
	}
	return TemplateValue{Value: value, Sensitive: parameterValueSensitive(raw, tag)}, nil
}
