package deploy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// modelUpdateConfigItem mirrors one entry of the deployment template's
// configs list. PID is the parameter ID in the selected environment.
type modelUpdateConfigItem struct {
	PID   string `json:"pid"`
	Key   string `json:"key"`
	Value string `json:"value"`
	Type  string `json:"type"`
	Name  string `json:"name"`
}

// Validate every row of the saved template. Preserve its order, repeated IDs,
// and literal value bytes for the configuration service to interpret.
func readModelUpdateConfigItems(step document) ([]modelUpdateConfigItem, error) {
	var rows []document
	switch values := step["configs"].(type) {
	case []any:
		if values != nil {
			rows = make([]document, len(values))
			for i, value := range values {
				switch row := value.(type) {
				case map[string]any:
					rows[i] = row
				case document:
					rows[i] = row
				}
			}
		}
	case []document:
		rows = values
	}
	if rows == nil {
		return nil, modelError("更新配置的 configs 须为数组")
	}
	items := make([]modelUpdateConfigItem, 0, len(rows))
	for i, row := range rows {
		if row == nil {
			return nil, modelError(fmt.Sprintf("更新配置第 %d 项须为对象", i+1))
		}
		var item modelUpdateConfigItem
		for _, field := range []struct {
			key  string
			dest *string
		}{{"key", &item.Key}, {"value", &item.Value}, {"type", &item.Type}, {"name", &item.Name}, {"pid", &item.PID}} {
			key := field.key
			value, ok := row[key].(string)
			if !ok && row[key] != nil {
				// Fastjson converts a structured String DTO field to compact
				// JSON and scalar numbers and booleans to their textual form.
				var encoded bytes.Buffer
				encoder := json.NewEncoder(&encoded)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(row[key]); err == nil {
					value = strings.TrimSuffix(encoded.String(), "\n")
				}
			}
			*field.dest = value
			if strings.TrimSpace(value) == "" {
				return nil, modelError(fmt.Sprintf("更新配置第 %d 项的 %s 须为非空字符串", i+1, key))
			}
		}
		items = append(items, item)
	}
	return items, nil
}
