package modelfile

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"syscall"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/outbound"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

func (s Service) OpenIACFile(ctx context.Context, rule contract.IACFileRule) (io.ReadCloser, int64, error) {
	unavailable := contract.ModelError("无法读取当前环境登记的源文件")
	switch rule.Source {
	case "attachment":
		var data []byte
		if rule.App == "" || rule.App != s.ParameterApp || rule.Environment != s.ParameterEnvironment || s.DB == nil {
			return nil, 0, unavailable
		}
		err := s.DB.QueryRowContext(ctx, `SELECT body FROM software_artifacts
 WHERE artifact_type='template_attachment' AND id=$1 AND app_id=$2 AND filename=$3
 AND body IS NOT NULL AND octet_length(body) <= $4`, rule.Reference, rule.App, rule.FileName, contract.MaxArchive).Scan(&data)
		if err != nil || len(data) > contract.MaxArchive {
			return nil, 0, unavailable
		}
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
	case "local":
		before, err := os.Lstat(rule.LocalFile)
		if err != nil || !before.Mode().IsRegular() {
			return nil, 0, unavailable
		}
		f, err := os.OpenFile(rule.LocalFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, 0, unavailable
		}
		now, err := f.Stat()
		if err != nil || !os.SameFile(before, now) {
			f.Close()
			return nil, 0, unavailable
		}
		return f, now.Size(), nil
	case "s3":
		bucket, err := runconfig.New(s.Service).KittingSourceBucket(ctx)
		if err != nil {
			return nil, 0, err
		}
		if bucket != rule.Bucket || !s.Store.Configured() {
			return nil, 0, contract.ModelError("登记桶与本环境的齐套对象源不符")
		}
		f, size, err := s.Store.OpenObject(ctx, bucket, rule.Reference)
		if err != nil {
			return nil, 0, unavailable
		}
		return f, size, nil
	case "url":
		componentPurpose := outbound.Purpose{Name: "component-file-url", UserSupplied: true}
		if err := outbound.CheckPurposeURL(ctx, nil, componentPurpose, rule.Reference); err != nil {
			return nil, 0, contract.ModelError("目标地址被出站安全策略拦截: " + err.Error())
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rule.Reference, nil)
		if err != nil {
			return nil, 0, unavailable
		}
		req.Header.Set("Accept-Encoding", "identity")
		client := outbound.NewClient(nil, componentPurpose, 5*time.Minute,
			outbound.WithDisableCompression(true),
			outbound.WithDisableKeepAlives(true),
			outbound.WithUseLastResponse(),
		)
		res, err := client.Do(req)
		if err != nil {
			return nil, 0, unavailable
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return nil, 0, unavailable
		}
		return res.Body, res.ContentLength, nil
	}
	return nil, 0, unavailable
}
