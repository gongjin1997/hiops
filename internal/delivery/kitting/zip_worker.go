package kitting

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	"hiops/internal/software"
)

const maxKittingZIPBytes int64 = 256 << 20
const maxKittingZIPExpanded int64 = 512 << 20
const maxKittingZIPEntry int64 = 128 << 20

func (j packageJob) openMoveSource(ctx context.Context) (io.ReadCloser, int64, error) {
	body, size, err := j.openMoveSourceFile(ctx)
	if j.sourcePresence != nil && *j.sourcePresence == "" {
		switch {
		case err == nil:
			*j.sourcePresence = "1"
		case errors.Is(err, os.ErrNotExist) || errors.Is(err, objectstore.ErrObjectNotFound):
			*j.sourcePresence = "0"
		}
	}
	return body, size, err
}

func (j packageJob) openMoveSourceFile(ctx context.Context) (io.ReadCloser, int64, error) {
	if j.sourceDir == "" {
		return j.stores.source.OpenObject(ctx, j.stores.from, j.src)
	}
	if !filepath.IsAbs(j.sourceDir) {
		return nil, 0, errors.New("制品文件源必须是绝对路径")
	}
	root, err := os.OpenRoot(j.sourceDir)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(j.src))
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, 0, errors.New("源制品不是常规文件")
	}
	return file, info.Size(), nil
}

func (j packageJob) executeKittingZIP(ctx context.Context) (bool, string) {
	body, size, err := j.openMoveSource(ctx)
	if err != nil {
		return false, "源 ZIP 制品读取失败"
	}
	defer body.Close()
	if size > maxKittingZIPBytes {
		return false, "ZIP 制品超出可处理大小"
	}
	directory, release, err := software.NewDownloadStage()
	if err != nil {
		return false, "无法创建 ZIP 私有暂存文件"
	}
	defer release()
	staged, err := os.OpenFile(filepath.Join(directory, "archive.zip"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return false, "无法创建 ZIP 私有暂存文件"
	}
	defer staged.Close()
	n, err := io.Copy(staged, io.LimitReader(body, maxKittingZIPBytes+1))
	if err != nil || n > maxKittingZIPBytes || (size >= 0 && size != n) {
		return false, "ZIP 制品已损坏或超出上限"
	}
	archive, err := zip.NewReader(staged, n)
	if err != nil || len(archive.File) == 0 || len(archive.File) > catalog.MaxKittingArtifacts {
		return false, "ZIP 制品格式或条目数量无效"
	}
	files := make(map[string]*zip.File)
	var expanded int64
	for _, file := range archive.File {
		name := strings.TrimSuffix(file.Name, "/")
		if !wire.ValidTemplatePath(name) || len(name) > 512 {
			return false, "ZIP 包含不在目标目录内的文件"
		}
		if file.FileInfo().IsDir() {
			continue
		}
		if !file.Mode().IsRegular() || file.UncompressedSize64 > uint64(maxKittingZIPEntry) || files[name] != nil {
			return false, "ZIP 包含不支持、重复或过大的文件"
		}
		expanded += int64(file.UncompressedSize64)
		if expanded > maxKittingZIPExpanded {
			return false, "ZIP 展开总大小超出上限"
		}
		files[name] = file
	}
	if len(files) == 0 {
		return false, "ZIP 制品没有常规文件"
	}
	type zipEntry struct {
		file   *zip.File
		size   int64
		digest [32]byte
	}
	entries := make([]zipEntry, 0, len(files))
	for _, file := range archive.File {
		if files[file.Name] == nil {
			continue
		}
		stream, err := file.Open()
		if err != nil {
			return false, "ZIP 条目无法读取"
		}
		size := int64(file.UncompressedSize64)
		digest, err := artifactHash(ctx, stream, size)
		_ = stream.Close()
		if err != nil {
			return false, "ZIP 条目未通过解压和校验"
		}
		entries = append(entries, zipEntry{file, size, digest})
	}
	for _, entry := range entries {
		err := j.publishVerifiedArtifact(ctx, path.Join(j.dst, entry.file.Name), entry.size, entry.digest, entry.file.Open)
		if err != nil {
			return false, err.Error()
		}
	}
	return true, "ZIP 条目已写入目标仓库"
}
