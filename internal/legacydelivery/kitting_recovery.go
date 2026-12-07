package legacydelivery

import (
	"context"
	"path"
	"strconv"
	"strings"
)

const slimBuildAttachment = "SlimBuildJson Model"
const slimRootFSAttachment = "ROOTFSLIST Model"

func kittingNeedsRestore(manifest object) bool {
	return strings.EqualFold(str(manifest["download_mode"]), "slim")
}

func kittingOperateType(manifest object) string {
	if kittingNeedsRestore(manifest) {
		return "revert"
	}
	return "nuzip"
}

func addKittingRecovery(ctx context.Context, source *kittingSource, manifest kittingManifest, targetBase string, contract kittingParseContract, catalog *parsedKitting) error {
	if catalog.kind != "classic" || !kittingNeedsRestore(manifest.content) {
		return nil
	}
	config := asObject(manifest.content["build_config"])
	if config == nil {
		return ruleArgumentError("精简齐套清单缺少 build_config")
	}
	oneKit := str(manifest.content["kitting_type"]) == "1"
	attachmentBase, rootFSDirectory := ".", "."
	if !oneKit {
		id := str(config["id"])
		if !kittingID.MatchString(id) {
			return ruleArgumentError("精简齐套还原目录标识无效")
		}
		attachmentBase, rootFSDirectory = path.Join(id, "target"), path.Join(id, "target")
	} else {
		rootFSDirectory = "baseimage"
	}
	manifestDir := path.Dir(manifest.key)
	buildKey := path.Join(manifestDir, attachmentBase, "build.json")
	rootKey := path.Join(manifestDir, rootFSDirectory, "default-rootfs-list.json")
	build, err := source.readManifest(ctx, buildKey)
	if err != nil {
		return ruleArgumentError("无法读取精简齐套的 build.json")
	}
	buildConfig := asObject(build.content["build_config"])
	if buildConfig == nil {
		buildConfig = build.content
	}
	paths, err := slimKittingImagePaths(buildConfig, oneKit)
	if err != nil {
		return err
	}
	for _, item := range catalog.items {
		if str(item["type"]) != "docker-image" {
			continue
		}
		file := str(item["fullname"])
		key, ok := paths[file]
		if !ok {
			return ruleArgumentError("精简镜像没有匹配的 build.json 路径")
		}
		item["origpath"] = path.Join(manifestDir, attachmentBase, key)
		if contract.family != "" {
			item["currpath"] = item["origpath"]
			delete(item, "mediumpath")
		}
		item["requiresRestore"] = "1"
	}
	version := contract.version
	if version == "" {
		version = firstKittingValue(manifest.content, "version", "Version")
	}
	attachments := []object{
		recoveryAttachment(buildKey, targetBase, version, slimBuildAttachment, "build"),
		recoveryAttachment(rootKey, targetBase, version, slimRootFSAttachment, "rootfs"),
	}
	baseSources := anySlice(config["sources"])
	if len(baseSources) > maxKittingArtifacts {
		return ruleArgumentError("精简齐套基础镜像描述超过上限")
	}
	for _, value := range baseSources {
		row := asObject(value)
		if str(row["category"]) != "runtime" {
			continue
		}
		location := str(row["location"])
		if value := asObject(row["location"]); value != nil {
			location = str(value["uri"])
		}
		name := path.Base(location)
		relative, ok := paths[name]
		if !ok {
			return ruleArgumentError("基础镜像没有匹配的 build.json 路径")
		}
		key := path.Join(manifestDir, attachmentBase, relative)
		attachment := recoveryAttachment(key, targetBase, version, "Base Image", "base-image")
		attachment["type"], attachment["name"], attachment["fullname"] = "base-image", name, name
		attachments = append(attachments, attachment)
	}
	limit := maxKittingArtifacts
	if contract.family == "foundation" {
		limit += 3 + len(baseSources)
	}
	if len(catalog.items)+len(attachments) > limit {
		return ruleArgumentError("含恢复附件的齐套制品数量超出上限")
	}
	ordered := make([]object, 0, len(catalog.items)+len(attachments))
	ordered = append(ordered, attachments[:2]...)
	ordered = append(ordered, catalog.items[0])
	ordered = append(ordered, attachments[2:]...)
	catalog.items = append(ordered, catalog.items[1:]...)
	for index, item := range catalog.items {
		item["serialNumber"] = strconv.Itoa(index + 1)
	}
	return nil
}

func recoveryAttachment(key, targetBase, version, category, role string) object {
	return object{
		"type": "json", "origpath": key, "name": path.Base(key), "fullname": path.Base(key), "pathname": path.Base(key),
		"version": version, "packcate": category, "currpath": path.Join(targetBase, key), "restoreRole": role,
		"isorigpackexist": "-1", "iscurrpackexist": "-1", "ismidpackexist": "-1", "iszippack": "0",
	}
}

func anySlice(v any) []any {
	out, _ := v.([]any)
	return out
}

func slimKittingImagePaths(config object, oneKit bool) (map[string]string, error) {
	out := map[string]string{}
	for _, group := range []string{"ignoreds", "sources"} {
		for _, raw := range anySlice(config[group]) {
			row := asObject(raw)
			location := asObject(row["location"])
			uri := str(location["uri"])
			if group == "sources" {
				_, relative, ok := strings.Cut(uri, "/target/")
				if !ok {
					return nil, ruleArgumentError("恢复源没有可识别的 target 目录")
				}
				uri = relative
			}
			uri = strings.Trim(uri, "/")
			if oneKit || (group == "ignoreds" && str(row["category"]) == "runtime") {
				root := strings.Trim(str(asObject(row["root"])["uri"]), "/")
				if !validTemplatePath(root) || strings.Contains(root, "/") {
					return nil, ruleArgumentError("恢复源根目录无效")
				}
				if !validTemplatePath(uri) {
					return nil, ruleArgumentError("恢复源附件路径无效")
				}
				uri = path.Join(root, uri)
			}
			if !validTemplatePath(uri) {
				return nil, ruleArgumentError("恢复源附件路径无效")
			}
			name := path.Base(uri)
			if prior := out[name]; prior != "" && prior != uri {
				return nil, ruleArgumentError("恢复源包含同名但不同路径的附件")
			}
			out[name] = uri
		}
	}
	return out, nil
}
