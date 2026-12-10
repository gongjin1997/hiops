package catalog

import (
	"context"
	"path"
	"strconv"
	"strings"

	"hiops/internal/delivery/wire"
)

const slimBuildAttachment = "SlimBuildJson Model"
const slimRootFSAttachment = "ROOTFSLIST Model"

func kittingNeedsRestore(manifest wire.Object) bool {
	return strings.EqualFold(wire.Str(manifest["download_mode"]), "slim")
}

func KittingOperateType(manifest wire.Object) string {
	if kittingNeedsRestore(manifest) {
		return "revert"
	}
	return "nuzip"
}

func addKittingRecovery(ctx context.Context, source *KittingSource, manifest KittingManifest, targetBase string, contract ParseContract, catalog *ParsedKitting) error {
	if !kittingNeedsRestore(manifest.Content) {
		return nil
	}
	config := wire.AsObject(manifest.Content["build_config"])
	if config == nil {
		return wire.RuleArgumentError("精简齐套清单缺少 build_config")
	}
	oneKit := wire.Str(manifest.Content["kitting_type"]) == "1"
	attachmentBase, rootFSDirectory := ".", "."
	if !oneKit {
		id := wire.Str(config["id"])
		if !KittingID.MatchString(id) {
			return wire.RuleArgumentError("精简齐套还原目录标识无效")
		}
		attachmentBase, rootFSDirectory = path.Join(id, "target"), path.Join(id, "target")
	} else {
		rootFSDirectory = "baseimage"
	}
	manifestDir := path.Dir(manifest.Key)
	buildKey := path.Join(manifestDir, attachmentBase, "build.json")
	rootKey := path.Join(manifestDir, rootFSDirectory, "default-rootfs-list.json")
	build, err := source.ReadManifest(ctx, buildKey)
	if err != nil {
		return wire.RuleArgumentError("无法读取精简齐套的 build.json")
	}
	buildConfig := wire.AsObject(build.Content["build_config"])
	if buildConfig == nil {
		buildConfig = build.Content
	}
	paths, err := slimKittingImagePaths(buildConfig, oneKit)
	if err != nil {
		return err
	}
	for _, item := range catalog.Items {
		if wire.Str(item["type"]) != "docker-image" {
			continue
		}
		file := wire.Str(item["fullname"])
		key, ok := paths[file]
		if !ok {
			return wire.RuleArgumentError("精简镜像没有匹配的 build.json 路径")
		}
		item["origpath"] = path.Join(manifestDir, attachmentBase, key)
		if contract.Family != "" {
			item["currpath"] = item["origpath"]
			delete(item, "mediumpath")
		}
		item["requiresRestore"] = "1"
	}
	version := contract.Version
	if version == "" {
		version = FirstKittingValue(manifest.Content, "version", "Version")
	}
	attachments := []wire.Object{
		recoveryAttachment(buildKey, targetBase, version, slimBuildAttachment, "build"),
		recoveryAttachment(rootKey, targetBase, version, slimRootFSAttachment, "rootfs"),
	}
	baseSources := anySlice(config["sources"])
	if len(baseSources) > MaxKittingArtifacts {
		return wire.RuleArgumentError("精简齐套基础镜像描述超过上限")
	}
	for _, value := range baseSources {
		row := wire.AsObject(value)
		if wire.Str(row["category"]) != "runtime" {
			continue
		}
		location := wire.Str(row["location"])
		if value := wire.AsObject(row["location"]); value != nil {
			location = wire.Str(value["uri"])
		}
		name := path.Base(location)
		relative, ok := paths[name]
		if !ok {
			return wire.RuleArgumentError("基础镜像没有匹配的 build.json 路径")
		}
		key := path.Join(manifestDir, attachmentBase, relative)
		attachment := recoveryAttachment(key, targetBase, version, "Base Image", "base-image")
		attachment["type"], attachment["name"], attachment["fullname"] = "base-image", name, name
		attachments = append(attachments, attachment)
	}
	limit := MaxKittingArtifacts
	if contract.Family == "foundation" {
		limit += 3 + len(baseSources)
	}
	if len(catalog.Items)+len(attachments) > limit {
		return wire.RuleArgumentError("含恢复附件的齐套制品数量超出上限")
	}
	ordered := make([]wire.Object, 0, len(catalog.Items)+len(attachments))
	ordered = append(ordered, attachments[:2]...)
	ordered = append(ordered, catalog.Items[0])
	ordered = append(ordered, attachments[2:]...)
	catalog.Items = append(ordered, catalog.Items[1:]...)
	for index, item := range catalog.Items {
		item["serialNumber"] = strconv.Itoa(index + 1)
	}
	return nil
}

func recoveryAttachment(key, targetBase, version, category, role string) wire.Object {
	return wire.Object{
		"type": "json", "origpath": key, "name": path.Base(key), "fullname": path.Base(key), "pathname": path.Base(key),
		"version": version, "packcate": category, "currpath": path.Join(targetBase, key), "restoreRole": role,
		"isorigpackexist": "-1", "iscurrpackexist": "-1", "ismidpackexist": "-1", "iszippack": "0",
	}
}

func anySlice(v any) []any {
	out, _ := v.([]any)
	return out
}

func slimKittingImagePaths(config wire.Object, oneKit bool) (map[string]string, error) {
	out := map[string]string{}
	for _, group := range []string{"ignoreds", "sources"} {
		for _, raw := range anySlice(config[group]) {
			row := wire.AsObject(raw)
			location := wire.AsObject(row["location"])
			uri := wire.Str(location["uri"])
			if group == "sources" {
				_, relative, ok := strings.Cut(uri, "/target/")
				if !ok {
					return nil, wire.RuleArgumentError("恢复源没有可识别的 target 目录")
				}
				uri = relative
			}
			uri = strings.Trim(uri, "/")
			if oneKit || (group == "ignoreds" && wire.Str(row["category"]) == "runtime") {
				root := strings.Trim(wire.Str(wire.AsObject(row["root"])["uri"]), "/")
				if !wire.ValidTemplatePath(root) || strings.Contains(root, "/") {
					return nil, wire.RuleArgumentError("恢复源根目录无效")
				}
				if !wire.ValidTemplatePath(uri) {
					return nil, wire.RuleArgumentError("恢复源附件路径无效")
				}
				uri = path.Join(root, uri)
			}
			if !wire.ValidTemplatePath(uri) {
				return nil, wire.RuleArgumentError("恢复源附件路径无效")
			}
			name := path.Base(uri)
			if prior := out[name]; prior != "" && prior != uri {
				return nil, wire.RuleArgumentError("恢复源包含同名但不同路径的附件")
			}
			out[name] = uri
		}
	}
	return out, nil
}
