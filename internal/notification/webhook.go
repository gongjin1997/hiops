package notification

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/notification/channelinput"
	"hiops/internal/outbound"
)

var purpose = outbound.Purpose{Name: "通知渠道", UserSupplied: true}

func (s *Service) checkedPolicy(ctx context.Context, tx *sql.Tx, raw string) (*outbound.Cache, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if s.Policy == nil {
		return nil, errors.New("出站策略不可用")
	}
	live, err := s.Policy(checkCtx, tx)
	if err != nil {
		return nil, errors.New("读取出站策略失败")
	}
	allow, err := outbound.ParseAllowlist(live.Allowlist)
	if err != nil {
		return nil, errors.New("出站策略配置无效")
	}
	// Read the policy afresh for each operation. Never mark the saved recipient
	// as registered infrastructure. The dialer checks the actual IP again.
	cache := outbound.NewCache(func(context.Context) (outbound.Policy, error) {
		return outbound.Policy{Strict: true, Allowlist: allow}, nil
	}, time.Minute)
	if channelinput.MaskWebhookURL(raw) == "" || outbound.CheckPurposeURL(checkCtx, cache, purpose, raw) != nil {
		return nil, invalid("url", "无法解析接收地址或出站策略不允许访问，请检查地址与安全设置")
	}
	return cache, nil
}

type outcome struct {
	status, message string
	retry           bool
}

func failed(message string) outcome { return outcome{status: "failed", message: message} }

var uncertain = outcome{status: "unknown", message: "未取得明确回执，结果待确认，未重复发送"}

func (d delivery) payload() []byte {
	if d.Purpose == "test" {
		return []byte(`{"event":"test","message":"这是一条通知渠道测试消息"}`)
	}
	// Only source references and event identities leave the system, never the
	// check URL, execution inputs, outputs, diagnostics or actor information.
	data, _ := json.Marshal(struct {
		DeliveryID   string `json:"deliveryId"`
		Environment  string `json:"environment"`
		Purpose      string `json:"purpose"`
		SourceID     string `json:"sourceId"`
		Event        string `json:"event"`
		EventVersion string `json:"eventVersion"`
	}{d.ID, d.Project, d.Purpose, d.Source, d.Event, d.Version})
	return data
}

func (s *Service) prepare(ctx context.Context, d delivery) (*http.Client, *http.Request, error) {
	raw, err := s.openURL(d.channel)
	if err != nil {
		return nil, nil, errors.New("接收地址无法解密，请检查凭据密钥")
	}
	policy, err := s.checkedPolicy(ctx, nil, raw)
	if err != nil {
		return nil, nil, errors.New("接收地址不可用，请检查出站策略与地址")
	}
	body := d.payload()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("接收地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hiops-Event", d.Event)
	req.Header.Set("X-Hiops-Delivery", d.ID)
	req.Header.Set("X-Hiops-Idempotency-Key", d.ID)
	if len(d.channel.signingEnc) > 0 {
		secret, err := keyring.OpenCredential(s.CredentialKey, "notification-signing:"+d.channel.ID, d.channel.signingEnc)
		if err != nil || secret == "" {
			return nil, nil, errors.New("签名配置不可用，请检查凭据密钥")
		}
		date, sig := httpx.SignHiopsHMACSHA256(req, body, secret, time.Now())
		req.Header.Set(httpx.HiopsDateHeader, date)
		req.Header.Set(httpx.HiopsSignatureHeader, sig)
	}
	client := outbound.NewClient(policy, purpose, 5*time.Second, outbound.WithDisableCompression(true), outbound.WithDisableKeepAlives(true), outbound.WithUseLastResponse())
	return client, req, nil
}

func send(client *http.Client, req *http.Request) outcome {
	resp, err := client.Do(req)
	if err != nil {
		var certError *tls.CertificateVerificationError
		switch {
		case errors.Is(err, outbound.ErrDenied):
			return failed("出站策略拒绝连接")
		case errors.As(err, &certError):
			return failed("接收端证书校验失败")
		default:
			return uncertain
		}
	}
	defer resp.Body.Close()
	// Never copy the response, even on failures. An oversized or interrupted
	// response cannot be treated as a confirmed test.
	const limit = 64 << 10
	if n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, limit+1)); err != nil || n > limit {
		return uncertain
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return outcome{status: "succeeded", message: "接收端已确认接收，不表示最终送达"}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return failed("接收端要求重定向，已拒绝跳转")
	}
	result := failed(fmt.Sprintf("接收端返回 HTTP %d，请核对渠道配置", resp.StatusCode))
	result.retry = resp.StatusCode == 429 || resp.StatusCode >= 500 && resp.StatusCode < 600
	return result
}
