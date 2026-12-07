package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"hiops/internal/agentproto"
)

const provisionBootNonce = "HIOPS_AGENT_PROVISION_BOOT_NONCE"
const provisionExecFD = "HIOPS_AGENT_PROVISION_EXEC_FD"
const provisionBootDirectory = "HIOPS_AGENT_PROVISION_BOOT_DIR"
const maxProvisionBinarySize int64 = 128 << 20

func (a *agent) reportProvisionBoot(ctx context.Context) error {
	nonce, directory := os.Getenv(provisionBootNonce), os.Getenv(provisionBootDirectory)
	if nonce == "" && directory == "" {
		return nil
	}
	if !agentproto.ValidProvisionDigest(nonce) || !filepath.IsAbs(directory) {
		return errors.New("节点监督器启动参数无效")
	}
	file, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	digest, err := provisionDigest(file)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	boot := agentproto.ProvisionBoot{Nonce: nonce, Digest: digest}
	encoded, err := json.Marshal(boot)
	if err != nil {
		return err
	}
	timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := a.request(timeout, http.MethodPost, agentproto.ProvisionObservePath, "", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	response.Body.Close()
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile("boot-"+nonce, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(digest)
	closeErr = f.Close()
	if err == nil {
		err = closeErr
	}
	return err
}

func provisionDigest(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxProvisionBinarySize {
		return "", errors.New("节点发行文件类型或大小无效")
	}
	sum := sha256.New()
	size, err := io.Copy(sum, io.LimitReader(file, maxProvisionBinarySize+1))
	if err != nil {
		return "", err
	}
	if size != info.Size() || size > maxProvisionBinarySize {
		return "", errors.New("节点发行文件读取期间发生变更")
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
