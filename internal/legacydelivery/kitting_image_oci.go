package legacydelivery

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
)

const ociImageConfigType = "application/vnd.oci.image.config.v1+json"
const ociImageLayerGzipType = "application/vnd.oci.image.layer.v1.tar+gzip"
const ociImageLayerTarType = "application/vnd.oci.image.layer.v1.tar"

var kittingOCIDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type ociImageEntry struct {
	kittingBlob
	Platform struct{ OS, Architecture string } `json:"platform"`
}

func stageOCIArchive(parts map[string]string, directory, expectedArchitecture string, lookup missingImageLayer) (kittingOCIImage, error) {
	var layout struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := readImageJSON(parts["oci-layout"], &layout); err != nil || layout.Version != "1.0.0" {
		return kittingOCIImage{}, errors.New("OCI 镜像目录版本无效")
	}
	var index struct {
		SchemaVersion int             `json:"schemaVersion"`
		Manifests     []ociImageEntry `json:"manifests"`
	}
	if err := readImageJSON(parts["index.json"], &index); err != nil || index.SchemaVersion != 2 || len(index.Manifests) == 0 {
		return kittingOCIImage{}, errors.New("OCI 镜像索引无效")
	}
	entry := index.Manifests[0]
	if len(index.Manifests) > 1 {
		found := false
		for _, candidate := range index.Manifests {
			if expectedArchitecture == "" || candidate.MediaType != kittingOCIManifest || candidate.Platform.OS != "linux" || candidate.Platform.Architecture != expectedArchitecture {
				continue
			}
			if found {
				return kittingOCIImage{}, errors.New("OCI 索引包含同一架构的多个可选镜像")
			}
			found = true
			entry = candidate
		}
		if !found {
			return kittingOCIImage{}, errors.New("OCI 索引缺少唯一匹配的已登记架构")
		}
	}
	if entry.Platform.OS != "" && entry.Platform.OS != "linux" || expectedArchitecture != "" && entry.Platform.Architecture != "" && entry.Platform.Architecture != expectedArchitecture {
		return kittingOCIImage{}, errors.New("OCI 索引与已登记系统或架构不符")
	}
	if expectedArchitecture == "" {
		expectedArchitecture = entry.Platform.Architecture
	}
	if entry.MediaType != kittingOCIManifest {
		return kittingOCIImage{}, errors.New("OCI 包包含不支持的清单类型")
	}
	manifest, err := verifiedOCIBlob(parts, entry.kittingBlob)
	if err != nil {
		return kittingOCIImage{}, err
	}
	var image kittingOCIImage
	if manifest.Size > maxImageMetadataBytes {
		return kittingOCIImage{}, errors.New("OCI 清单超出容量")
	}
	raw, err := os.ReadFile(manifest.File)
	if err != nil {
		return kittingOCIImage{}, err
	}
	err = json.Unmarshal(raw, &image)
	if err != nil || image.SchemaVersion != 2 || image.MediaType != "" && image.MediaType != kittingOCIManifest ||
		image.Config.MediaType != ociImageConfigType || image.Layers == nil || len(image.Layers) > 128 {
		return kittingOCIImage{}, errors.New("OCI 镜像清单无效")
	}
	image.MediaType = entry.MediaType
	image.manifest = raw
	image.Config, err = verifiedOCIBlob(parts, image.Config)
	if err != nil {
		return kittingOCIImage{}, err
	}
	diffIDs, err := imageMetadataDiffIDs(image.Config.File, expectedArchitecture, len(image.Layers))
	if err != nil {
		return kittingOCIImage{}, err
	}
	image.diffIDs = diffIDs
	for i, layer := range image.Layers {
		if layer.MediaType != ociImageLayerGzipType && layer.MediaType != ociImageLayerTarType {
			return kittingOCIImage{}, errors.New("OCI 镜像层编码不受支持")
		}
		if !kittingOCIDigest.MatchString(layer.Digest) || layer.Size <= 0 {
			return kittingOCIImage{}, errors.New("OCI 内容层描述无效")
		}
		key := "blobs/sha256/" + strings.TrimPrefix(layer.Digest, "sha256:")
		if parts[key] == "" && lookup != nil {
			blob, e := lookup(diffIDs[i], &layer)
			if e != nil {
				return kittingOCIImage{}, e
			}
			image.Layers[i] = blob
			continue
		}
		blob, err := verifiedOCIBlob(parts, layer)
		if err != nil {
			return kittingOCIImage{}, err
		}
		diffID := blob.Digest
		if layer.MediaType == ociImageLayerGzipType {
			var verified kittingBlob
			verified, diffID, err = stageImageLayer(blob.File, directory)
			if err != nil || verified.Digest != blob.Digest {
				return kittingOCIImage{}, errors.New("OCI 压缩内容层无效")
			}
		}
		if diffID != diffIDs[i] {
			return kittingOCIImage{}, errors.New("OCI 镜像内容层的解压摘要不匹配")
		}
		image.Layers[i] = blob
	}
	return image, nil
}

func verifiedOCIBlob(parts map[string]string, declared kittingBlob) (kittingBlob, error) {
	if !kittingOCIDigest.MatchString(declared.Digest) || declared.Size <= 0 {
		return kittingBlob{}, errors.New("OCI 镜像包含无效的内容摘要")
	}
	key := "blobs/sha256/" + strings.TrimPrefix(declared.Digest, "sha256:")
	file, exists := parts[key]
	if !exists {
		return kittingBlob{}, errors.New("OCI 镜像缺少声明的内容")
	}
	actual, err := imageBlob(file, declared.MediaType)
	if err != nil || actual.Size != declared.Size || actual.Digest != declared.Digest {
		return kittingBlob{}, errors.New("OCI 镜像实际内容与声明摘要不一致")
	}
	return actual, nil
}
