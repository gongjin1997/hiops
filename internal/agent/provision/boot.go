package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func ReportBoot(ctx context.Context, a *transport.Client) error {
	nonce, directory := os.Getenv(transport.ProvisionBootNonce), os.Getenv(transport.ProvisionBootDirectory)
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
	digest, err := transport.ProvisionDigest(file)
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
	response, err := a.Request(timeout, http.MethodPost, agentproto.ProvisionObservePath, "", bytes.NewReader(encoded))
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
