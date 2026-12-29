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
	"net/url"
	"slices"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/notification/channelinput"
	"hiops/internal/notification/message"
	"hiops/internal/notification/robot"
	"hiops/internal/outbound"
)

var purpose = outbound.Purpose{Name: "通知渠道", UserSupplied: true}

// Each save or send reads current settings. Recipients always use strict
// address checks, even when the platform allows general outbound traffic.
func (s *Service) recipientCache(ctx context.Context, tx *sql.Tx, robotHost string) (*outbound.Cache, error) {
	if s.Policy == nil {
		return nil, errors.New("出站策略不可用")
	}
	live, err := s.Policy(ctx, tx)
	if err != nil {
		return nil, errors.New("读取出站策略失败")
	}
	if robotHost != "" && (live.Strict || len(live.Allowlist) > 0) && !slices.Contains(live.Allowlist, robotHost) {
		return nil, invalid("url", policyHint(robotHost))
	}
	live.Strict = true
	policy, err := live.Compile()
	if err != nil {
		return nil, errors.New("出站策略配置无效")
	}
	return outbound.NewCache(func(context.Context) (outbound.Policy, error) { return policy, nil }, time.Minute), nil
}

func (s *Service) checkedPolicy(ctx context.Context, tx *sql.Tx, kind, raw string) (*outbound.Cache, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	host, masked := channelinput.RobotHost(kind), channelinput.MaskWebhookURL(raw)
	if host != "" && masked != host {
		return nil, invalid("url", "机器人接收地址与渠道不匹配")
	}
	cache, err := s.recipientCache(checkCtx, tx, host)
	if err != nil {
		return nil, err
	}
	if masked == "" || outbound.CheckPurposeURL(checkCtx, cache, purpose, raw) != nil {
		if host != "" {
			return nil, invalid("url", policyHint(host))
		}
		return nil, invalid("url", "无法解析接收地址或出站策略不允许访问，请检查地址与安全设置")
	}
	return cache, nil
}

func policyHint(host string) string {
	return "请检查出站策略与地址，严格模式需将 " + host + " 加入允许列表"
}

type outcome struct {
	status, message string
	retry, limited  bool
}

func failed(message string) outcome { return outcome{status: "failed", message: message} }

var uncertain = outcome{status: "unknown", message: "未取得明确回执，结果待确认，未重复发送"}

func (d delivery) payload(target *url.URL, secret string, at time.Time) ([]byte, error) {
	id := message.Identity{DeliveryID: d.ID, Environment: d.Project, Purpose: d.Purpose, SourceID: d.Source, Event: d.Event, EventVersion: d.Version}
	// Queued before migration 180: no reliable event-time names exist.
	if d.snapshot == nil && d.channel.Kind == channelinput.KindWebhook {
		if d.Purpose == "test" {
			return []byte(`{"event":"test","message":"这是一条通知渠道测试消息"}`), nil
		}
		return json.Marshal(id)
	}
	body, err := message.Render(id, d.snapshot)
	if err != nil {
		return nil, err
	}
	if d.channel.Kind == channelinput.KindWebhook {
		return json.Marshal(body)
	}
	return robot.Encode(d.channel.Kind, target, body.Text, secret, at)
}

func (s *Service) prepare(ctx context.Context, d delivery) (*http.Client, *http.Request, error) {
	raw, err := s.openURL(d.channel)
	if err != nil {
		return nil, nil, errors.New("接收地址无法解密，请检查凭据密钥")
	}
	policy, err := s.checkedPolicy(ctx, nil, d.channel.Kind, raw)
	if err != nil {
		if host := channelinput.RobotHost(d.channel.Kind); host != "" {
			return nil, nil, errors.New(policyHint(host))
		}
		return nil, nil, errors.New("接收地址不可用，请检查出站策略与地址")
	}
	var secret string
	if len(d.channel.signingEnc) > 0 {
		secret, err = keyring.OpenCredential(s.CredentialKey, SigningOwner(d.channel.ID), d.channel.signingEnc)
		if err != nil || secret == "" {
			return nil, nil, errors.New("签名配置不可用，请检查凭据密钥")
		}
	}
	target, err := url.Parse(raw)
	if err != nil {
		return nil, nil, errors.New("接收地址无效")
	}
	now := time.Now()
	body, err := d.payload(target, secret, now)
	if err != nil {
		return nil, nil, errors.New("通知快照或渠道配置无效，未发送")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("接收地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if d.channel.Kind == channelinput.KindWebhook {
		req.Header.Set("X-Hiops-Event", d.Event)
		req.Header.Set("X-Hiops-Delivery", d.ID)
		req.Header.Set("X-Hiops-Idempotency-Key", d.ID)
		if secret != "" {
			date, sig := httpx.SignHiopsHMACSHA256(req, body, secret, now)
			req.Header.Set(httpx.HiopsDateHeader, date)
			req.Header.Set(httpx.HiopsSignatureHeader, sig)
		}
	}
	client := outbound.NewClient(policy, purpose, 5*time.Second, outbound.WithDisableCompression(), outbound.WithDisableKeepAlives(), outbound.WithUseLastResponse())
	return client, req, nil
}

func send(client *http.Client, req *http.Request, kind string) outcome {
	resp, err := client.Do(req)
	if err != nil {
		var certError *tls.CertificateVerificationError
		switch {
		case errors.Is(err, outbound.ErrDenied):
			if host := channelinput.RobotHost(kind); host != "" {
				return failed(policyHint(host))
			}
			return failed("出站策略拒绝连接")
		case errors.As(err, &certError):
			return failed("接收端证书校验失败")
		default:
			return uncertain
		}
	}
	defer resp.Body.Close()
	const limit = 64 << 10
	if resp.ContentLength > limit {
		return uncertain
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil || len(body) == limit && resp.ContentLength != limit {
		return uncertain
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return failed("接收端要求重定向，已拒绝跳转")
	}
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	if kind != channelinput.KindWebhook {
		code, limited, ok := robot.Receipt(kind, body)
		if ok && code != 0 {
			result := failed(fmt.Sprintf("机器人返回错误码 %d", code))
			result.limited = limited || resp.StatusCode == 429
			return result
		}
		if success && !ok {
			return uncertain
		}
	}
	if success {
		return outcome{status: "succeeded", message: "接收端已确认接收，不表示最终送达"}
	}
	result := failed(fmt.Sprintf("接收端返回 HTTP %d，请核对渠道配置", resp.StatusCode))
	result.limited = kind != channelinput.KindWebhook && resp.StatusCode == 429
	result.retry = resp.StatusCode == 429 || resp.StatusCode >= 500 && resp.StatusCode < 600
	return result
}
