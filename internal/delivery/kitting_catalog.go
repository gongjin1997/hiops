package delivery

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/manifestdigest"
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
	if err = b.addManifest(ctx, manifest, "", 0); err != nil {
		return parsedKitting{}, err
	}
	if err = addKittingRecovery(ctx, source, manifest, targetBase, b.contract, &b.catalog); err != nil {
		return parsedKitting{}, err
	}
	if b.contract.version == "" && len(b.catalog.items) <= 1 {
		return parsedKitting{}, ruleArgumentError("制品清单中没有可登记的制品")
	}
	if err = verifyKittingCatalogDigests(ctx, source, b.catalog.items); err != nil {
		return parsedKitting{}, err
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
	if _, err := kittingKind(manifest.content); err != nil {
		return err
	}
	b.seen[manifest.key], b.visiting[manifest.key] = true, true
	defer delete(b.visiting, manifest.key)
	if err := b.addItem(object{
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
	items, ok := manifest.content["artifactory"].([]any)
	if !ok {
		return ruleArgumentError("不支持的清单格式")
	}
	if b.contract.family == "foundation" && len(items) > maxKittingArtifacts {
		return ruleArgumentError("工程制品超过 1024 条")
	}
	for _, entry := range items {
		row := asObject(entry)
		if row == nil {
			return ruleArgumentError("齐套制品条目格式无效")
		}
		item, err := b.artifact(manifest, row, service)
		if err != nil {
			return err
		}
		itemService := str(item["serviceName"])
		if len(b.filters) == 0 || str(item["type"]) == "base-image" || b.filters[itemService] || b.contract.version == "" {
			if err = b.addItem(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *kittingCatalogBuilder) artifact(manifest kittingManifest, in object, service string) (object, error) {
	item, err := kittingArtifact(manifest, in, service, b.targetBase)
	if err != nil || b.contract.version == "" {
		return item, err
	}
	item["ruleInput"] = in
	raw := firstKittingValue(in, "path", "Path")
	segments := strings.FieldsFunc(raw, func(c rune) bool { return c == '/' })
	if len(segments) < 3 {
		// Earlier Go catalogs also permit a contained short relative path.
		return item, nil
	}
	if firstKittingValue(in, "service_name", "serviceName", "ServiceName", "Service") == "" {
		item["serviceName"] = segments[0]
	}
	if firstKittingValue(in, "version", "Version") == "" {
		item["version"] = segments[1]
	}
	leaf := segments[len(segments)-1]
	item["fullname"] = leaf
	if str(item["type"]) != "docker-image" && firstKittingValue(in, "name") == "" {
		item["name"] = leaf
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
		name := strings.TrimSuffix(leaf, ".zip")
		key := strings.TrimSuffix(str(item["origpath"]), ".zip") + "/"
		item["name"], item["fullname"], item["origpath"], item["currpath"] = name+"/", name, key, key
	}
	return item, nil
}

func kittingArtifact(manifest kittingManifest, in object, service, targetBase string) (object, error) {
	file := firstKittingValue(in, "path", "Path")
	if file == "" {
		return nil, ruleArgumentError("齐套制品路径不能为空")
	}
	dir := str(in["directory"])
	subKitting := ""
	if str(manifest.content["kitting_type"]) == "1" {
		subKitting = strings.Trim(str(in["sub_kitting_name"]), "/")
		if !validTemplatePath(subKitting) || strings.Contains(subKitting, "/") {
			return nil, ruleArgumentError("子齐套目录无效")
		}
	}
	sourceKey, err := kittingRelative(manifest.key, subKitting, dir, file)
	if err != nil {
		return nil, err
	}
	base := path.Base(sourceKey)
	if service == "" {
		service = firstKittingValue(in, "service_name", "serviceName", "ServiceName", "Service")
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
	kindName := firstKittingValue(in, "type", "Type", "artifact_type")
	if kindName == "" {
		kindName = "file"
	}
	displayName := base
	if rawName := firstKittingValue(in, "name"); rawName != "" && validTemplatePath(rawName) && !strings.Contains(rawName, "/") {
		displayName = rawName
	}
	declaredSHA, err := manifestdigest.ValidateDeclaredSHA256(firstKittingValue(in, "checksum_sha256", "sha256", "checksum"))
	if err != nil {
		return nil, ruleArgumentError(sourceKey + "：" + err.Error())
	}
	out := object{
		"origpackid": firstKittingValue(in, "id", "ID", "ArtifactID"), "type": kindName, "tagInfo": tag,
		"pathType": firstKittingValue(in, "path_type", "isOnline"), "origdirectory": dir, "origpath": sourceKey,
		"pathname": firstKittingValue(in, "pathname", "path", "Path"), "currpath": path.Join(targetBase, sourceKey), "version": version,
		"kittingPath": file,
		"name":        displayName, "fullname": base, "serviceName": service, "packcate": category, "schematar": schema,
		"checksumSha256": declaredSHA,
		"checksumMd5":    firstKittingValue(in, "checksum_md5", "md5"),
	}
	if kindName == "base-image" {
		out["restoreRole"] = "base-image"
		if category == "-1" {
			out["packcate"] = "Base Image"
		}
	}
	if kindName == "docker-image" {
		out["imageType"] = str(in["image_type"])
		if kittingBool(in["requires_restore"]) || kittingBool(in["requiresRestore"]) {
			out["requiresRestore"] = "1"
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

func kittingBool(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		trimmed := strings.TrimSpace(v)
		return trimmed == "1" || strings.EqualFold(trimmed, "true")
	default:
		return false
	}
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

func verifyKittingCatalogDigests(ctx context.Context, source *kittingSource, items []object) error {
	if source == nil || !source.verifyDigests {
		return nil
	}
	var artifacts []manifestdigest.Artifact
	for _, item := range items {
		sha := strings.TrimSpace(str(item["checksumSha256"]))
		if sha == "" {
			continue
		}
		origPath := str(item["origpath"])
		if strings.HasSuffix(origPath, "/") && str(item["iszippack"]) == "1" {
			origPath = strings.TrimSuffix(origPath, "/") + ".zip"
		}
		artifacts = append(artifacts, manifestdigest.Artifact{
			Path:   origPath,
			SHA256: sha,
			MD5:    str(item["checksumMd5"]),
		})
	}
	if len(artifacts) == 0 {
		return nil
	}
	if source.sourceDir != "" {
		root, err := os.OpenRoot(source.sourceDir)
		if err != nil {
			return ruleArgumentError("无法打开齐套挂载目录以校验制品摘要")
		}
		defer root.Close()
		localArtifacts := make([]manifestdigest.Artifact, len(artifacts))
		for i, a := range artifacts {
			localArtifacts[i] = manifestdigest.Artifact{
				Path:   filepath.FromSlash(a.Path),
				SHA256: a.SHA256,
				MD5:    a.MD5,
			}
		}
		if res := manifestdigest.Verify(root, localArtifacts); !res.OK() {
			return ruleArgumentError("制品摘要校验失败：" + res.Problems[0].String())
		}
		return nil
	}
	if source.open == nil {
		return nil
	}
	for _, a := range artifacts {
		body, _, err := source.open(ctx, a.Path)
		if err != nil {
			return ruleArgumentError("无法读取制品以校验摘要：" + a.Path)
		}
		err = manifestdigest.VerifyReader(body, a.Path, a.SHA256)
		body.Close()
		if err != nil {
			return ruleArgumentError("制品摘要校验失败：" + err.Error())
		}
	}
	return nil
}
