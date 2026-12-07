package legacydelivery

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

const maxImageArchiveBytes int64 = 2 << 30
const maxImageMetadataBytes int64 = 2 << 20

type kittingBlob struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType"`
	File      string `json:"-"`
}

type kittingOCIImage struct {
	SchemaVersion int           `json:"schemaVersion"`
	MediaType     string        `json:"mediaType"`
	Config        kittingBlob   `json:"config"`
	Layers        []kittingBlob `json:"layers"`
	manifest      []byte
	diffIDs       []string
}

type missingImageLayer func(diffID string, encoded *kittingBlob) (kittingBlob, error)

// The budget is shared by the target archive and any base archives opened for it.
func stageDockerArchive(ctx context.Context, source io.Reader, directory, expectedArchitecture string, remaining *int64, lookup missingImageLayer) (kittingOCIImage, error) {
	archive, closeArchive, err := imageArchiveReader(source, directory)
	if err != nil {
		return kittingOCIImage{}, err
	}
	defer closeArchive()
	parts, err := stageDockerParts(ctx, archive, directory, remaining)
	if err != nil {
		return kittingOCIImage{}, err
	}
	// Docker save may emit both layouts, while older OCI exports are
	// represented exclusively by index.json and content-addressed blobs.
	if parts["manifest.json"] == "" && parts["oci-layout"] != "" {
		return stageOCIArchive(parts, directory, expectedArchitecture, lookup)
	}
	var manifest []struct {
		Config string
		Layers []string
	}
	if err = readImageJSON(parts["manifest.json"], &manifest); err != nil || len(manifest) != 1 ||
		manifest[0].Layers == nil || len(manifest[0].Layers) > 128 {
		return kittingOCIImage{}, errors.New("镜像归档必须包含一个 Docker 镜像和有效内容层")
	}
	record := manifest[0]
	config := parts[record.Config]
	diffIDs, err := imageMetadataDiffIDs(config, expectedArchitecture, len(record.Layers))
	if err != nil {
		return kittingOCIImage{}, err
	}
	image := kittingOCIImage{SchemaVersion: 2, MediaType: kittingOCIManifest, diffIDs: diffIDs,
		Layers: make([]kittingBlob, 0, len(record.Layers))}
	image.Config, err = imageBlob(config, ociImageConfigType)
	if err != nil {
		return kittingOCIImage{}, err
	}
	for i, key := range record.Layers {
		if !validTemplatePath(key) {
			return kittingOCIImage{}, errors.New("镜像配置中的内容层路径无效")
		}
		if parts[key] == "" && lookup != nil {
			blob, e := lookup(diffIDs[i], nil)
			if e != nil {
				return kittingOCIImage{}, e
			}
			image.Layers = append(image.Layers, blob)
			continue
		}
		blob, diffID, err := stageImageLayer(parts[key], directory)
		if err != nil || diffID != diffIDs[i] {
			return kittingOCIImage{}, errors.New("镜像内容层和配置摘要不匹配")
		}
		image.Layers = append(image.Layers, blob)
	}
	return image, nil
}

func imageArchiveReader(input io.Reader, directory string) (io.Reader, func(), error) {
	b := bufio.NewReader(input)
	header, _ := b.Peek(4)
	if len(header) == 4 && string(header) == "PK\x03\x04" {
		staged, err := os.CreateTemp(directory, "zip-")
		if err != nil {
			return nil, nil, err
		}
		removeZIP := func() { _ = staged.Close(); _ = os.Remove(staged.Name()) }
		n, err := io.Copy(staged, io.LimitReader(b, maxImageArchiveBytes+1))
		if err != nil || n > maxImageArchiveBytes {
			removeZIP()
			return nil, nil, errors.New("ZIP 镜像归档不完整或超出上限")
		}
		z, err := zip.NewReader(staged, n)
		if err != nil || len(z.File) > 256 {
			removeZIP()
			return nil, nil, errors.New("ZIP 镜像目录无效")
		}
		var selected *zip.File
		for _, entry := range z.File {
			name := strings.TrimSuffix(entry.Name, "/")
			if !validTemplatePath(name) {
				removeZIP()
				return nil, nil, errors.New("ZIP 镜像条目路径无效")
			}
			if entry.FileInfo().IsDir() {
				continue
			}
			suffix := strings.ToLower(name)
			if strings.HasSuffix(suffix, ".tar") || strings.HasSuffix(suffix, ".tar.gz") || strings.HasSuffix(suffix, ".tgz") {
				if selected != nil || !entry.Mode().IsRegular() || entry.UncompressedSize64 > uint64(maxImageArchiveBytes) {
					removeZIP()
					return nil, nil, errors.New("ZIP 镜像必须含一个普通 TAR 归档")
				}
				selected = entry
			}
		}
		if selected == nil {
			removeZIP()
			return nil, nil, errors.New("ZIP 镜像缺少 TAR 归档")
		}
		entry, err := selected.Open()
		if err != nil {
			removeZIP()
			return nil, nil, err
		}
		reader, closeReader, err := openImageGzip(entry)
		if err != nil {
			entry.Close()
			removeZIP()
			return nil, nil, err
		}
		return reader, func() { closeReader(); entry.Close(); removeZIP() }, nil
	}
	return openImageGzip(b)
}

func openImageGzip(input io.Reader) (io.Reader, func(), error) {
	b := bufio.NewReader(input)
	header, _ := b.Peek(2)
	if len(header) != 2 || header[0] != 0x1f || header[1] != 0x8b {
		return b, func() {}, nil
	}
	reader, err := gzip.NewReader(b)
	if err != nil {
		return nil, nil, err
	}
	return reader, func() { _ = reader.Close() }, nil
}

func stageDockerParts(ctx context.Context, input io.Reader, directory string, remaining *int64) (map[string]string, error) {
	limited := &io.LimitedReader{R: input, N: maxImageArchiveBytes + 1}
	tr := tar.NewReader(limited)
	files := map[string]string{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if h.Typeflag == tar.TypeDir && (name == "" || name == ".") {
			continue
		}
		if !validTemplatePath(name) || len(name) > 512 || len(files) >= 512 {
			return nil, errors.New("镜像归档目录或条目数无效")
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || files[name] != "" || h.Size < 0 || h.Size > maxImageArchiveBytes || h.Size > *remaining {
			return nil, errors.New("镜像归档包含无效或重复文件")
		}
		*remaining -= h.Size
		f, err := os.CreateTemp(directory, "image-part-")
		if err != nil {
			return nil, err
		}
		count, copyErr := io.Copy(f, tr)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil || count != h.Size {
			return nil, errors.New("镜像条目未完整暂存")
		}
		files[name] = f.Name()
	}
	if _, err := io.Copy(io.Discard, limited); err != nil || limited.N <= 0 {
		return nil, errors.New("镜像归档完整性无效或超出上限")
	}
	return files, nil
}

func readImageJSON(file string, output any) error {
	if file == "" {
		return errors.New("镜像归档缺少配置文件")
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageMetadataBytes+1))
	if err != nil || len(data) > int(maxImageMetadataBytes) {
		return errors.New("镜像配置文件过大")
	}
	return json.Unmarshal(data, output)
}

func imageBlob(file, media string) (kittingBlob, error) {
	f, err := os.Open(file)
	if err != nil {
		return kittingBlob{}, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	return kittingBlob{Digest: "sha256:" + hex.EncodeToString(hash.Sum(nil)), Size: n, MediaType: media, File: file}, err
}

func stageImageLayer(file, directory string) (kittingBlob, string, error) {
	f, err := os.Open(file)
	if err != nil {
		return kittingBlob{}, "", err
	}
	defer f.Close()
	b := bufio.NewReader(f)
	signature, _ := b.Peek(2)
	isGzip := len(signature) == 2 && signature[0] == 0x1f && signature[1] == 0x8b
	reader, closeReader, err := openImageGzip(b)
	if err != nil {
		return kittingBlob{}, "", err
	}
	defer closeReader()
	diff := sha256.New()
	out := io.Writer(diff)
	var compressed *os.File
	var gzipWriter *gzip.Writer
	if !isGzip {
		compressed, err = os.CreateTemp(directory, "image-layer-")
		if err != nil {
			return kittingBlob{}, "", err
		}
		defer compressed.Close()
		file = compressed.Name()
		gzipWriter = gzip.NewWriter(compressed)
		out = io.MultiWriter(diff, gzipWriter)
	}
	n, err := io.Copy(out, io.LimitReader(reader, maxImageArchiveBytes+1))
	if err == nil && gzipWriter != nil {
		err = gzipWriter.Close()
		if err == nil {
			err = compressed.Close()
		}
	}
	if err != nil || n > maxImageArchiveBytes {
		return kittingBlob{}, "", errors.New("镜像层无法读取或超出上限")
	}
	if !validTemplatePath(path.Base(file)) {
		return kittingBlob{}, "", errors.New("镜像内容层文件无效")
	}
	blob, err := imageBlob(file, ociImageLayerGzipType)
	return blob, "sha256:" + hex.EncodeToString(diff.Sum(nil)), err
}

func imageMetadataDiffIDs(config, expectedArchitecture string, layerCount int) ([]string, error) {
	var metadata struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		RootFS       struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := readImageJSON(config, &metadata); err != nil || metadata.OS != "linux" ||
		(metadata.Architecture != "amd64" && metadata.Architecture != "arm64") ||
		(expectedArchitecture != "" && metadata.Architecture != expectedArchitecture) ||
		metadata.RootFS.Type != "layers" || metadata.RootFS.DiffIDs == nil || len(metadata.RootFS.DiffIDs) != layerCount {
		return nil, errors.New("镜像配置和已登记架构或内容层不匹配")
	}
	for _, digest := range metadata.RootFS.DiffIDs {
		if !kittingOCIDigest.MatchString(digest) {
			return nil, errors.New("镜像配置中的文件系统摘要无效")
		}
	}
	return metadata.RootFS.DiffIDs, nil
}
