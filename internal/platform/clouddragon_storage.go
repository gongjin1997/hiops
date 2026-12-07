package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
)

func (s *Server) publishCloudDragonOBS(ctx context.Context, mode, location, source, digest string, size int64) error {
	store := s.options.Delivery.Storage
	if mode == "false" || mode == "" && store.Endpoint == "" {
		return nil
	}
	staged, err := os.Open(source)
	if err != nil {
		return errors.New("CloudDragon 已验签的制品无法用于 OBS 提交")
	}
	defer staged.Close()
	metadata := map[string]string{"filename": path.Base(location), "source": "CloudDragon"}
	if err := store.PutStreamWithMetadata(ctx, "", location, staged, size, metadata); err != nil {
		return errors.New("OBS 未确认 CloudDragon 制品提交")
	}
	remote, declared, err := store.OpenObject(ctx, "", location)
	if err != nil {
		return errors.New("无法回放 OBS 中的 CloudDragon 制品")
	}
	defer remote.Close()
	sum := sha256.New()
	actual, err := io.Copy(sum, io.LimitReader(remote, size+1))
	if err != nil || declared >= 0 && declared != size || actual != size || hex.EncodeToString(sum.Sum(nil)) != digest {
		return errors.New("OBS 回放的 CloudDragon 制品与已验签内容不一致")
	}
	return nil
}
