package catalog

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/manifestdigest"
	"hiops/internal/delivery/wire"
)

type ParsedKitting struct {
	Kind  string
	Items []wire.Object
}

type ParseContract struct {
	Family, Version string
}

type kittingCatalogBuilder struct {
	source     *KittingSource
	filters    map[string]bool
	seen       map[string]bool
	visiting   map[string]bool
	catalog    ParsedKitting
	now        int64
	targetBase string
	contract   ParseContract
}

func BuildKittingCatalog(ctx context.Context, source *KittingSource, manifest KittingManifest, targetBase string, filters map[string]bool, contracts ...ParseContract) (ParsedKitting, error) {
	kind, err := kittingKind(manifest.Content)
	if err != nil {
		return ParsedKitting{}, err
	}
	b := kittingCatalogBuilder{
		source: source, filters: filters, seen: map[string]bool{}, visiting: map[string]bool{},
		catalog: ParsedKitting{Kind: kind, Items: []wire.Object{}}, now: time.Now().UnixMilli(), targetBase: targetBase,
	}
	if len(contracts) != 0 {
		b.contract = contracts[0]
	}
	if err = b.addManifest(ctx, manifest, "", 0); err != nil {
		return ParsedKitting{}, err
	}
	if err = addKittingRecovery(ctx, source, manifest, targetBase, b.contract, &b.catalog); err != nil {
		return ParsedKitting{}, err
	}
	if b.contract.Version == "" && len(b.catalog.Items) <= 1 {
		return ParsedKitting{}, wire.RuleArgumentError("制品清单中没有可登记的制品")
	}
	if err = verifyKittingCatalogDigests(ctx, source, b.catalog.Items); err != nil {
		return ParsedKitting{}, err
	}
	if b.contract.Family == "foundation" {
		prefix := strconv.FormatInt(b.now, 10)
		for index, item := range b.catalog.Items {
			item["serialNumber"] = prefix + strconv.Itoa(index)
			item["createdDate"] = b.now
		}
	}
	return b.catalog, nil
}

func (b *kittingCatalogBuilder) addManifest(ctx context.Context, manifest KittingManifest, service string, depth int) error {
	if depth > 8 || b.visiting[manifest.Key] {
		return wire.RuleArgumentError("齐套清单存在循环或层级过深")
	}
	if b.seen[manifest.Key] {
		return nil
	}
	if _, err := kittingKind(manifest.Content); err != nil {
		return err
	}
	b.seen[manifest.Key], b.visiting[manifest.Key] = true, true
	defer delete(b.visiting, manifest.Key)
	if err := b.addItem(wire.Object{
		"type": "json", "origpath": manifest.Key, "pathname": path.Base(manifest.Key), "name": path.Base(manifest.Key),
		"fullname": path.Base(manifest.Key), "currpath": path.Join(b.targetBase, manifest.Key), "packcate": "-1",
		"serviceName": service, "version": FirstKittingValue(manifest.Content, "version", "Version"),
	}); err != nil {
		return err
	}
	if b.contract.Version != "" {
		item := b.catalog.Items[len(b.catalog.Items)-1]
		item["version"], item["packcate"] = b.contract.Version, "Kitting Model"
		item["currpath"] = item["origpath"]
	}
	items, ok := manifest.Content["artifactory"].([]any)
	if !ok {
		return wire.RuleArgumentError("不支持的清单格式")
	}
	if b.contract.Family == "foundation" && len(items) > MaxKittingArtifacts {
		return wire.RuleArgumentError("工程制品超过 1024 条")
	}
	for _, entry := range items {
		row := wire.AsObject(entry)
		if row == nil {
			return wire.RuleArgumentError("齐套制品条目格式无效")
		}
		item, err := b.artifact(manifest, row, service)
		if err != nil {
			return err
		}
		itemService := wire.Str(item["serviceName"])
		if len(b.filters) == 0 || wire.Str(item["type"]) == "base-image" || b.filters[itemService] || b.contract.Version == "" {
			if err = b.addItem(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *kittingCatalogBuilder) artifact(manifest KittingManifest, in wire.Object, service string) (wire.Object, error) {
	item, err := kittingArtifact(manifest, in, service, b.targetBase)
	if err != nil || b.contract.Version == "" {
		return item, err
	}
	item["ruleInput"] = in
	raw := FirstKittingValue(in, "path", "Path")
	segments := strings.FieldsFunc(raw, func(c rune) bool { return c == '/' })
	if len(segments) < 3 {
		// Earlier Go catalogs also permit a contained short relative path.
		return item, nil
	}
	if FirstKittingValue(in, "service_name", "serviceName", "ServiceName", "Service") == "" {
		item["serviceName"] = segments[0]
	}
	if FirstKittingValue(in, "version", "Version") == "" {
		item["version"] = segments[1]
	}
	leaf := segments[len(segments)-1]
	item["fullname"] = leaf
	if wire.Str(item["type"]) != "docker-image" && FirstKittingValue(in, "name") == "" {
		item["name"] = leaf
	}
	if wire.Str(manifest.Content["kitting_type"]) == "1" {
		subkit := strings.Trim(wire.Str(in["sub_kitting_name"]), "/")
		slim := kittingNeedsRestore(manifest.Content)
		key := manifest.Key
		if b.contract.Family == "foundation" && (!slim || wire.Str(item["type"]) == "package") {
			key = path.Join(b.contract.Version, wire.Str(manifest.Content["name"]), path.Base(manifest.Key))
		}
		dir := wire.Str(in["directory"])
		var origPath string
		switch {
		case slim && wire.Str(item["type"]) == "package":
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
	if b.contract.Family == "foundation" && strings.HasSuffix(raw, ".zip") {
		name := strings.TrimSuffix(leaf, ".zip")
		key := strings.TrimSuffix(wire.Str(item["origpath"]), ".zip") + "/"
		item["name"], item["fullname"], item["origpath"], item["currpath"] = name+"/", name, key, key
	}
	return item, nil
}

func kittingArtifact(manifest KittingManifest, in wire.Object, service, targetBase string) (wire.Object, error) {
	file := FirstKittingValue(in, "path", "Path")
	if file == "" {
		return nil, wire.RuleArgumentError("齐套制品路径不能为空")
	}
	dir := wire.Str(in["directory"])
	subKitting := ""
	if wire.Str(manifest.Content["kitting_type"]) == "1" {
		subKitting = strings.Trim(wire.Str(in["sub_kitting_name"]), "/")
		if !wire.ValidTemplatePath(subKitting) || strings.Contains(subKitting, "/") {
			return nil, wire.RuleArgumentError("子齐套目录无效")
		}
	}
	sourceKey, err := kittingRelative(manifest.Key, subKitting, dir, file)
	if err != nil {
		return nil, err
	}
	base := path.Base(sourceKey)
	if service == "" {
		service = FirstKittingValue(in, "service_name", "serviceName", "ServiceName", "Service")
	}
	parts := strings.Split(strings.TrimPrefix(file, "/"), "/")
	version := FirstKittingValue(in, "version", "Version")
	if len(parts) >= 3 {
		if service == "" {
			service = parts[0]
		}
		if version == "" {
			version = parts[1]
		}
	}
	if version == "" {
		version = FirstKittingValue(manifest.Content, "version", "Version")
	}
	tag := FirstKittingValue(in, "tag_info", "artifact_labels")
	category, schema, _ := strings.Cut(tag, "&")
	if category == "" {
		category = "-1"
	}
	kindName := FirstKittingValue(in, "type", "Type", "artifact_type")
	if kindName == "" {
		kindName = "file"
	}
	displayName := base
	if rawName := FirstKittingValue(in, "name"); rawName != "" && wire.ValidTemplatePath(rawName) && !strings.Contains(rawName, "/") {
		displayName = rawName
	}
	declaredSHA, err := manifestdigest.ValidateDeclaredSHA256(FirstKittingValue(in, "checksum_sha256", "sha256", "checksum"))
	if err != nil {
		return nil, wire.RuleArgumentError(sourceKey + "：" + err.Error())
	}
	out := wire.Object{
		"origpackid": FirstKittingValue(in, "id", "ID", "ArtifactID"), "type": kindName, "tagInfo": tag,
		"pathType": FirstKittingValue(in, "path_type", "isOnline"), "origdirectory": dir, "origpath": sourceKey,
		"pathname": FirstKittingValue(in, "pathname", "path", "Path"), "currpath": path.Join(targetBase, sourceKey), "version": version,
		"kittingPath": file,
		"name":        displayName, "fullname": base, "serviceName": service, "packcate": category, "schematar": schema,
		"checksumSha256": declaredSHA,
		"checksumMd5":    FirstKittingValue(in, "checksum_md5", "md5"),
	}
	if kindName == "base-image" {
		out["restoreRole"] = "base-image"
		if category == "-1" {
			out["packcate"] = "Base Image"
		}
	}
	if kindName == "docker-image" {
		out["imageType"] = wire.Str(in["image_type"])
		if kittingBool(in["requires_restore"]) || kittingBool(in["requiresRestore"]) {
			out["requiresRestore"] = "1"
		}
		out["mediumpath"] = out["currpath"]
		imageName, _, _ := strings.Cut(path.Base(wire.Str(out["pathname"])), ":")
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

func (b *kittingCatalogBuilder) addItem(item wire.Object) error {
	limit := MaxKittingArtifacts
	if b.contract.Family == "foundation" {
		limit++
	}
	if len(b.catalog.Items) >= limit {
		return wire.RuleArgumentError("齐套制品数量超出上限")
	}
	item["serialNumber"] = strconv.Itoa(len(b.catalog.Items) + 1)
	item["createdDate"] = b.now
	item["isorigpackexist"], item["iscurrpackexist"], item["ismidpackexist"] = "-1", "-1", "-1"
	if wire.Str(item["iszippack"]) == "" {
		item["iszippack"] = "0"
	}
	b.catalog.Items = append(b.catalog.Items, item)
	return nil
}

func FirstKittingValue(row wire.Object, fields ...string) string {
	for _, key := range fields {
		if value := wire.Str(row[key]); value != "" {
			return value
		}
	}
	return ""
}

func verifyKittingCatalogDigests(ctx context.Context, source *KittingSource, items []wire.Object) error {
	if source == nil || !source.verifyDigests {
		return nil
	}
	var artifacts []manifestdigest.Artifact
	for _, item := range items {
		sha := strings.TrimSpace(wire.Str(item["checksumSha256"]))
		if sha == "" {
			continue
		}
		origPath := wire.Str(item["origpath"])
		if strings.HasSuffix(origPath, "/") && wire.Str(item["iszippack"]) == "1" {
			origPath = strings.TrimSuffix(origPath, "/") + ".zip"
		}
		artifacts = append(artifacts, manifestdigest.Artifact{
			Path:   origPath,
			SHA256: sha,
			MD5:    wire.Str(item["checksumMd5"]),
		})
	}
	if len(artifacts) == 0 {
		return nil
	}
	if source.sourceDir != "" {
		root, err := os.OpenRoot(source.sourceDir)
		if err != nil {
			return wire.RuleArgumentError("无法打开齐套挂载目录以校验制品摘要")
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
			return wire.RuleArgumentError("制品摘要校验失败：" + res.Problems[0].String())
		}
		return nil
	}
	if source.open == nil {
		return nil
	}
	for _, a := range artifacts {
		body, _, err := source.open(ctx, a.Path)
		if err != nil {
			return wire.RuleArgumentError("无法读取制品以校验摘要：" + a.Path)
		}
		err = manifestdigest.VerifyReader(body, a.Path, a.SHA256)
		body.Close()
		if err != nil {
			return wire.RuleArgumentError("制品摘要校验失败：" + err.Error())
		}
	}
	return nil
}
