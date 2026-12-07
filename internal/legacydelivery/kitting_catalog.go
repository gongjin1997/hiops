package legacydelivery

import (
	"context"
	"path"
	"strconv"
	"strings"
	"time"
)

type parsedKitting struct {
	kind  string
	items []object
}

type kittingParseContract struct {
	family, version string
}

type kittingCatalogBuilder struct {
	source     *kittingSource
	filters    map[string]bool
	seen       map[string]bool
	visiting   map[string]bool
	catalog    parsedKitting
	now        int64
	targetBase string
	contract   kittingParseContract
}

func buildKittingCatalog(ctx context.Context, source *kittingSource, manifest kittingManifest, targetBase string, filters map[string]bool, contracts ...kittingParseContract) (parsedKitting, error) {
	kind, err := kittingKind(manifest.content)
	if err != nil {
		return parsedKitting{}, err
	}
	b := kittingCatalogBuilder{
		source: source, filters: filters, seen: map[string]bool{}, visiting: map[string]bool{},
		catalog: parsedKitting{kind: kind, items: []object{}}, now: time.Now().UnixMilli(), targetBase: targetBase,
	}
	if len(contracts) != 0 {
		b.contract = contracts[0]
	}
	if b.contract.family == "foundation" && kind != "classic" {
		return parsedKitting{}, ruleArgumentError("该接口只接受 classic 工程清单")
	}
	if err = b.addManifest(ctx, manifest, "", 0); err != nil {
		return parsedKitting{}, err
	}
	if kind == "Service-Product" {
		if err = b.addHEAMBaseImages(ctx, manifest); err != nil {
			return parsedKitting{}, err
		}
	}
	if err = addKittingRecovery(ctx, source, manifest, targetBase, b.contract, &b.catalog); err != nil {
		return parsedKitting{}, err
	}
	if b.contract.version == "" && len(b.catalog.items) <= 1 {
		return parsedKitting{}, ruleArgumentError("制品清单中没有可登记的制品")
	}
	if b.contract.family == "foundation" {
		prefix := strconv.FormatInt(b.now, 10)
		for index, item := range b.catalog.items {
			item["serialNumber"] = prefix + strconv.Itoa(index)
			item["createdDate"] = b.now
		}
	}
	return b.catalog, nil
}

func (b *kittingCatalogBuilder) addManifest(ctx context.Context, manifest kittingManifest, service string, depth int) error {
	if depth > 8 || b.visiting[manifest.key] {
		return ruleArgumentError("齐套清单存在循环或层级过深")
	}
	if b.seen[manifest.key] {
		return nil
	}
	kind, err := kittingKind(manifest.content)
	if err != nil {
		return err
	}
	b.seen[manifest.key], b.visiting[manifest.key] = true, true
	defer delete(b.visiting, manifest.key)
	if kind == "classic" || b.contract.version == "" {
		if err = b.addItem(object{
			"type": "json", "origpath": manifest.key, "pathname": path.Base(manifest.key), "name": path.Base(manifest.key),
			"fullname": path.Base(manifest.key), "currpath": path.Join(b.targetBase, manifest.key), "packcate": "-1",
			"serviceName": service, "version": firstKittingValue(manifest.content, "version", "Version"),
		}); err != nil {
			return err
		}
		if b.contract.version != "" {
			item := b.catalog.items[len(b.catalog.items)-1]
			item["version"], item["packcate"] = b.contract.version, "Kitting Model"
			item["currpath"] = item["origpath"]
		}
	}
	if kind == "classic" || kind == "Service-Product" {
		itemsKey := "artifactory"
		if kind != "classic" {
			itemsKey = "Artifacts"
		}
		items, ok := manifest.content[itemsKey].([]any)
		if !ok {
			return ruleArgumentError("齐套制品清单缺少有效的制品数组")
		}
		if b.contract.family == "foundation" && len(items) > maxKittingArtifacts {
			return ruleArgumentError("工程制品超过 1024 条")
		}
		for _, entry := range items {
			row := asObject(entry)
			if row == nil {
				return ruleArgumentError("齐套制品条目格式无效")
			}
			item, err := b.artifact(manifest, row, kind, service)
			if err != nil {
				return err
			}
			itemService := str(item["serviceName"])
			if len(b.filters) != 0 && kind != "classic" && str(item["type"]) != "baseimage" && str(row["microservice_name"]) == "" {
				return ruleArgumentError("HEAM 制品缺少 microservice_name")
			}
			if len(b.filters) == 0 || str(item["type"]) == "baseimage" || b.filters[itemService] || b.contract.version == "" && (kind == "classic" || itemService == "") {
				if err = b.addItem(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return b.addHEAMChildren(ctx, manifest, kind, depth)
}

func (b *kittingCatalogBuilder) artifact(manifest kittingManifest, in object, kind, service string) (object, error) {
	item, err := kittingArtifact(manifest, in, kind, service, b.targetBase)
	if err != nil || b.contract.version == "" {
		return item, err
	}
	item["ruleInput"] = in
	raw := firstKittingValue(in, "path", "Path")
	if kind != "classic" {
		if head, rest, ok := strings.Cut(raw, "/"); ok && head != "" {
			key, err := kittingRelative(manifest.key, rest)
			if err != nil {
				return nil, err
			}
			item["origpath"], item["currpath"] = key, key
		}
		delete(item, "mediumpath")
		item["version"], item["serviceName"] = str(in["version"]), str(in["microservice_name"])
		if name := str(in["name"]); name != "" {
			item["name"] = name
		}
		return item, nil
	}
	segments := strings.FieldsFunc(raw, func(c rune) bool { return c == '/' })
	if len(segments) < 3 {
		// Earlier Go catalogs also permit a contained short relative path.
		return item, nil
	}
	item["serviceName"], item["version"], item["fullname"] = segments[0], segments[1], segments[2]
	if str(item["type"]) != "docker-image" {
		item["name"] = segments[2]
	}
	if str(manifest.content["kitting_type"]) == "1" {
		subkit := strings.Trim(str(in["sub_kitting_name"]), "/")
		slim := kittingNeedsRestore(manifest.content)
		key := manifest.key
		if b.contract.family == "foundation" && (!slim || str(item["type"]) == "package") {
			key = path.Join(b.contract.version, str(manifest.content["name"]), path.Base(manifest.key))
		}
		dir := str(in["directory"])
		var origPath string
		switch {
		case slim && str(item["type"]) == "package":
			origPath, err = kittingRelative(key, subkit, subkit, dir, raw)
		case slim:
			origPath, err = kittingRelative(key, dir, raw)
		default:
			origPath, err = kittingRelative(key, subkit, dir, raw)
		}
		if err != nil {
			return nil, err
		}
		item["origpath"], item["currpath"] = origPath, origPath
	}
	if b.contract.family == "foundation" && strings.HasSuffix(raw, ".zip") {
		name := strings.TrimSuffix(segments[2], ".zip")
		key := strings.TrimSuffix(str(item["origpath"]), ".zip") + "/"
		item["name"], item["fullname"], item["origpath"], item["currpath"] = name+"/", name, key, key
	}
	return item, nil
}

func kittingArtifact(manifest kittingManifest, in object, kind, service, targetBase string) (object, error) {
	file := firstKittingValue(in, "path", "Path")
	if file == "" {
		return nil, ruleArgumentError("齐套制品路径不能为空")
	}
	dir, subKitting := "", ""
	if kind == "classic" {
		dir = str(in["directory"])
		if str(manifest.content["kitting_type"]) == "1" {
			subKitting = strings.Trim(str(in["sub_kitting_name"]), "/")
			if !validTemplatePath(subKitting) || strings.Contains(subKitting, "/") {
				return nil, ruleArgumentError("classic 子齐套目录无效")
			}
		}
	}
	sourceKey, err := kittingRelative(manifest.key, subKitting, dir, file)
	if err != nil {
		return nil, err
	}
	base := path.Base(sourceKey)
	if kind != "classic" && str(in["microservice_name"]) != "" {
		service = str(in["microservice_name"])
	} else if service == "" {
		service = firstKittingValue(in, "ServiceName", "service_name", "Service", "serviceName")
	}
	parts := strings.Split(strings.TrimPrefix(file, "/"), "/")
	version := firstKittingValue(in, "version", "Version")
	if len(parts) >= 3 {
		if service == "" {
			service = parts[0]
		}
		if version == "" {
			version = parts[1]
		}
	}
	if version == "" {
		version = firstKittingValue(manifest.content, "version", "Version")
	}
	tag := firstKittingValue(in, "tag_info", "artifact_labels")
	category, schema, _ := strings.Cut(tag, "&")
	if category == "" {
		category = "-1"
	}
	kindName := firstKittingValue(in, "Type", "type", "artifact_type")
	if kindName == "" {
		kindName = "file"
	}
	out := object{
		"origpackid": firstKittingValue(in, "id", "ID", "ArtifactID"), "type": kindName, "tagInfo": tag,
		"pathType": firstKittingValue(in, "path_type", "isOnline"), "origdirectory": dir, "origpath": sourceKey,
		"pathname": firstKittingValue(in, "pathname", "path", "Path"), "currpath": path.Join(targetBase, sourceKey), "version": version,
		"kittingPath": file,
		"name":        base, "fullname": base, "serviceName": service, "packcate": category, "schematar": schema,
		"checksumSha256": firstKittingValue(in, "checksum_sha256", "sha256", "checksum"),
		"checksumMd5":    firstKittingValue(in, "checksum_md5", "md5"),
	}
	if kind != "classic" {
		out["heam"] = "1"
		out["signatureFilepath"] = str(in["signature_filepath"])
		out["origdirectory"] = str(in["module_name"])
		if raw := str(in["name"]); raw != "" && validTemplatePath(raw) && !strings.Contains(raw, "/") {
			out["name"] = raw
		}
		if kindName == "baseimage" {
			out["packcate"] = "Base Image"
		}
	}
	if kindName == "docker-image" {
		imageType := str(in["image_type"])
		out["imageType"] = imageType
		if kind != "classic" && imageType == "partition" {
			out["requiresRestore"] = "1"
			out["baseImageName"] = str(in["base_image_name"])
			out["baseImageVersion"] = str(in["base_image_version"])
		}
		out["mediumpath"] = out["currpath"]
		imageName, _, _ := strings.Cut(path.Base(str(out["pathname"])), ":")
		out["name"] = imageName
	}
	if strings.EqualFold(path.Ext(base), ".zip") {
		out["iszippack"] = "1"
	}
	return out, nil
}

func (b *kittingCatalogBuilder) addItem(item object) error {
	limit := maxKittingArtifacts
	if b.contract.family == "foundation" {
		limit++
	}
	if len(b.catalog.items) >= limit {
		return ruleArgumentError("齐套制品数量超出上限")
	}
	item["serialNumber"] = strconv.Itoa(len(b.catalog.items) + 1)
	item["createdDate"] = b.now
	item["isorigpackexist"], item["iscurrpackexist"], item["ismidpackexist"] = "-1", "-1", "-1"
	if str(item["iszippack"]) == "" {
		item["iszippack"] = "0"
	}
	b.catalog.items = append(b.catalog.items, item)
	return nil
}

func firstKittingValue(row object, fields ...string) string {
	for _, key := range fields {
		if value := str(row[key]); value != "" {
			return value
		}
	}
	return ""
}

func (b *kittingCatalogBuilder) addHEAMChildren(ctx context.Context, manifest kittingManifest, kind string, depth int) error {
	products, ok := manifest.content["Product"].([]any)
	if !ok || len(products) == 0 {
		return ruleArgumentError("HEAM 齐套清单缺少 Product")
	}
	for _, group := range []string{"Product", "BaseImage"} {
		items, _ := manifest.content[group].([]any)
		for _, raw := range items {
			entry := asObject(raw)
			zipKey := firstKittingValue(entry, "path", "Path")
			extension := path.Ext(zipKey)
			if entry == nil || !strings.EqualFold(extension, ".zip") ||
				!validTemplatePath(strings.TrimPrefix(zipKey, "/")) {
				return ruleArgumentError("HEAM 子制品引用无效")
			}
			directory := strings.TrimSuffix(path.Base(zipKey), extension)
			service := firstKittingValue(entry, "name", "Name", "ProductName", "ServiceName")
			if group == "Product" && service == "" {
				service = directory
			}
			key, err := kittingRelative(manifest.key, directory, "package.json")
			if err != nil {
				return err
			}
			if b.visiting[key] {
				return ruleArgumentError("HEAM 齐套清单存在循环")
			}
			if b.seen[key] {
				continue
			}
			child, err := b.source.readManifest(ctx, key)
			if err != nil {
				return err
			}
			// The nested parser treats the downloaded submanifest as an
			// Artifacts collection, including older files without KittingID.
			if _, hasID := child.content["KittingID"]; !hasID && child.content["Artifacts"] != nil {
				child.content["KittingID"] = directory
			}
			if err = b.addManifest(ctx, child, service, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
