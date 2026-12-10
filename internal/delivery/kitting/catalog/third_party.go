package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"path"
	"strings"

	"hiops/internal/delivery/wire"
)

const (
	thirdPartyDirName  = "third_party"
	thirdPartyJSONName = "thirdpackage.json"
	thirdPartyMaxBytes = 4 << 20
)

// parseThirdPartyKitting implements 1.9.13.535 ProjectThirdPartyKttingParser +
// ThirdPackDataExtractHandler: when {version}/third_party/thirdpackage.json exists
// on S3/object storage or kit mount, it extracts artifactory entries into kitting items compatible
// with ApplyKittingRules and package items table.
func parseThirdPartyKitting(ctx context.Context, source *KittingSource, projectID, version string) ([]wire.Object, error) {
	if source == nil || source.open == nil || version == "" {
		return nil, nil
	}
	jsonPath := path.Join(version, thirdPartyDirName, thirdPartyJSONName)
	rc, _, err := source.open(ctx, jsonPath)
	if err != nil {
		// Absence of third_party/thirdpackage.json is normal and non-fatal.
		return nil, nil
	}
	defer rc.Close()

	raw, err := io.ReadAll(io.LimitReader(rc, thirdPartyMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > thirdPartyMaxBytes {
		return nil, wire.RuleArgumentError("第三方齐套清单文件超过大小限制")
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, wire.RuleArgumentError("第三方齐套清单 JSON 格式无效")
	}
	artifactory, _ := doc["artifactory"].([]any)
	if len(artifactory) == 0 {
		return nil, nil
	}

	items := make([]wire.Object, 0, len(artifactory))
	for _, entry := range artifactory {
		packItem, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		relPath := strings.TrimSpace(wire.Str(packItem["path"]))
		if relPath == "" || strings.Contains(relPath, "..") || strings.HasPrefix(relPath, "/") {
			continue
		}
		id, err := wire.NewID()
		if err != nil {
			return nil, err
		}
		tagInfo := strings.TrimSpace(wire.Str(packItem["tag_info"]))
		if tagInfo == "" {
			tagInfo = "Third-party&NZ"
		}
		packcate, schematar := parseThirdPartyTagInfo(tagInfo)
		origPath := path.Join(version, relPath)
		isZip := "0"
		if strings.HasSuffix(strings.ToLower(relPath), ".zip") {
			isZip = "1"
		}
		items = append(items, wire.Object{
			"id":              id,
			"projectid":       projectID,
			"type":            wire.Str(packItem["Type"]),
			"tag_info":        tagInfo,
			"version":         version,
			"name":            wire.Str(packItem["name"]),
			"origdirectory":   FirstKittingValue(packItem, "service_name", "microservice_name"),
			"fullname":        path.Base(relPath),
			"origpath":        origPath,
			"currpath":        origPath,
			"iscurrpackexist": "-1",
			"isorigpackexist": "-1",
			"ismidpackexist":  "-1",
			"iszippack":       isZip,
			"packcate":        packcate,
			"schematar":       schematar,
			"thirdParty":      true,
		})
	}
	return items, nil
}

func parseThirdPartyTagInfo(tagInfo string) (packcate, schematar string) {
	parts := strings.FieldsFunc(tagInfo, func(r rune) bool {
		return r == '&' || r == '_'
	})
	if len(parts) == 0 {
		return "Third-party", "NZ"
	}
	packcate = strings.TrimSpace(parts[0])
	if packcate == "" {
		packcate = "Third-party"
	}
	if len(parts) > 1 {
		if strings.Contains(strings.ToUpper(parts[1]), "NZ") {
			return packcate, "NZ"
		}
		return packcate, "UZ"
	}
	return packcate, "UZ"
}

func recordThirdPartyItems(ctx context.Context, tx *sql.Tx, app, operator string, items []wire.Object) error {
	if len(items) == 0 {
		return nil
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.tables
 WHERE table_schema=current_schema() AND table_name='delivery_third_party_packages'
)`).Scan(&exists); err != nil || !exists {
		return nil
	}
	for _, item := range items {
		if tp, _ := item["thirdParty"].(bool); !tp {
			continue
		}
		id := wire.Str(item["id"])
		if id == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_third_party_packages(id,name,version,appid,path,description,created_by,last_updated_by,created_time,last_updated_time)
 VALUES($1,$2,$3,$4,$5,$6,$7,$7,clock_timestamp(),clock_timestamp())
 ON CONFLICT (id) DO UPDATE SET name=excluded.name,version=excluded.version,path=excluded.path,last_updated_by=excluded.last_updated_by,last_updated_time=clock_timestamp()`, id, wire.Str(item["name"]), wire.Str(item["version"]), app, wire.Str(item["origpath"]), wire.Str(item["tag_info"]), operator); err != nil {
			return err
		}
	}
	return nil
}
