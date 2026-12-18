package notification

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"hiops/internal/keyring"
	"hiops/internal/notification/channelinput"
	"hiops/internal/notification/message"
	"hiops/internal/outbound"
)

type preparedSMTP struct {
	policy   *outbound.Cache
	cfg      channelinput.SMTPConfig
	password string
	raw      []byte
}

func (s *Service) checkedSMTPPolicy(ctx context.Context, tx *sql.Tx, cfg channelinput.SMTPConfig) (*outbound.Cache, error) {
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
	cache := outbound.NewCache(func(context.Context) (outbound.Policy, error) {
		return outbound.Policy{Strict: true, Allowlist: allow}, nil
	}, time.Minute)
	target := channelinput.MaskSMTPTarget(cfg)
	if target == "" || outbound.CheckPurposeURL(checkCtx, cache, purpose, "https://"+target) != nil {
		return nil, invalid("smtpHost", "无法解析邮件服务器地址或出站策略不允许访问，请检查主机与安全设置")
	}
	return cache, nil
}

func (s *Service) prepareSMTP(ctx context.Context, d delivery) (*preparedSMTP, error) {
	rawTarget, err := s.openURL(d.channel)
	if err != nil {
		return nil, errors.New("邮件服务器配置无法解密，请检查凭据密钥")
	}
	cfg, ok := channelinput.DecodeSMTPTarget(rawTarget)
	if !ok {
		return nil, errors.New("邮件服务器配置无效，未发送")
	}
	policy, err := s.checkedSMTPPolicy(ctx, nil, cfg)
	if err != nil {
		return nil, errors.New("邮件服务器地址不可用，请检查出站策略与配置")
	}
	var password string
	if len(d.channel.signingEnc) > 0 {
		password, err = keyring.OpenCredential(s.CredentialKey, "notification-signing:"+d.channel.ID, d.channel.signingEnc)
		if err != nil || password == "" {
			return nil, errors.New("邮件认证密码不可用，请检查凭据密钥")
		}
	}
	id := message.Identity{
		DeliveryID:   d.ID,
		Environment:  d.Project,
		Purpose:      d.Purpose,
		SourceID:     d.Source,
		Event:        d.Event,
		EventVersion: d.Version,
	}
	var env message.Envelope
	if d.snapshot == nil {
		if d.Purpose != "test" {
			return nil, errors.New("通知快照或渠道配置无效，未发送")
		}
		env = message.Envelope{
			Identity: id,
			Message:  message.TestMessage,
			Title:    "【Hand Infra OPS】通知渠道测试",
			Text:     "【Hand Infra OPS】通知渠道测试\n收到这条消息说明渠道可用，不需要回复。\n来自 Hand Infra OPS",
		}
	} else {
		env, err = message.Render(id, d.snapshot)
		if err != nil {
			return nil, errors.New("通知快照或渠道配置无效，未发送")
		}
	}
	rawMsg, err := renderSMTPMessage(cfg, d, env, time.Now().UTC())
	if err != nil {
		return nil, errors.New("邮件内容生成失败，未发送")
	}
	return &preparedSMTP{
		policy:   policy,
		cfg:      cfg,
		password: password,
		raw:      rawMsg,
	}, nil
}

func hasHeaderInjection(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func renderSMTPMessage(cfg channelinput.SMTPConfig, d delivery, env message.Envelope, now time.Time) ([]byte, error) {
	if hasHeaderInjection(cfg.From) || hasHeaderInjection(d.ID) || hasHeaderInjection(d.Event) || hasHeaderInjection(d.Purpose) {
		return nil, errors.New("邮件头字段无效")
	}
	for _, rcpt := range cfg.To {
		if hasHeaderInjection(rcpt) {
			return nil, errors.New("邮件收件人地址无效")
		}
	}
	subject := strings.ReplaceAll(strings.ReplaceAll(env.Title, "\r", " "), "\n", " ")
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", cfg.From)
	fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(cfg.To, ", "))
	fmt.Fprintf(&buf, "Subject: %s\r\n", mime.BEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&buf, "Date: %s\r\n", now.Format(time.RFC1123Z))
	fmt.Fprintf(&buf, "Message-ID: <hiops-%s@hiops.local>\r\n", d.ID)
	fmt.Fprintf(&buf, "X-Hiops-Delivery: %s\r\n", d.ID)
	fmt.Fprintf(&buf, "X-Hiops-Event: %s\r\n", d.Event)
	fmt.Fprintf(&buf, "X-Hiops-Purpose: %s\r\n", d.Purpose)
	fmt.Fprintf(&buf, "X-Hiops-Idempotency-Key: %s\r\n", d.ID)
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: quoted-printable\r\n")
	buf.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&buf)
	normalized := strings.ReplaceAll(strings.ReplaceAll(env.Text, "\r\n", "\n"), "\n", "\r\n")
	if _, err := qp.Write([]byte(normalized)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sendSMTP(ctx context.Context, p *preparedSMTP) outcome {
	if p == nil {
		return failed("邮件配置无效，未发送")
	}
	deadline := time.Now().Add(10 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	dialCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	addr := net.JoinHostPort(p.cfg.Host, strconv.Itoa(p.cfg.Port))
	dialer := outbound.DialContext(p.policy, purpose, 5*time.Second)
	rawConn, err := dialer(dialCtx, "tcp", addr)
	if err != nil {
		if errors.Is(err, outbound.ErrDenied) {
			return failed("出站策略拒绝连接")
		}
		return outcome{status: "failed", message: "无法连接邮件服务器，请核对主机、端口与网络", retry: true}
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(deadline)

	tlsCfg := &tls.Config{ServerName: p.cfg.Host, MinVersion: tls.VersionTLS12}
	var client *smtp.Client
	switch p.cfg.TLSMode {
	case channelinput.SMTPTLSModeTLS:
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err = tlsConn.HandshakeContext(dialCtx); err != nil {
			return classifySMTPError(err, false)
		}
		client, err = smtp.NewClient(tlsConn, p.cfg.Host)
	case channelinput.SMTPTLSModeStartTLS:
		client, err = smtp.NewClient(rawConn, p.cfg.Host)
		if err == nil {
			if ok, _ := client.Extension("STARTTLS"); !ok {
				_ = client.Close()
				return failed("邮件服务器不支持所选加密方式")
			}
			err = client.StartTLS(tlsCfg)
		}
	default:
		client, err = smtp.NewClient(rawConn, p.cfg.Host)
	}
	if err != nil {
		if client != nil {
			_ = client.Close()
		}
		return classifySMTPError(err, false)
	}
	defer client.Close()

	if p.cfg.Username != "" {
		if p.password == "" {
			return failed("邮件认证配置不完整，请核对账号与密码")
		}
		ok, mechs := client.Extension("AUTH")
		if !ok {
			return failed("邮件服务器未开放认证能力，请核对配置")
		}
		encrypted := p.cfg.TLSMode == channelinput.SMTPTLSModeTLS || p.cfg.TLSMode == channelinput.SMTPTLSModeStartTLS
		if !encrypted && !isLoopbackHost(p.cfg.Host) {
			return failed("非加密连接不允许发送邮件认证凭据，请启用 STARTTLS 或 TLS")
		}
		auth := selectSMTPAuth(mechs, p.cfg.Username, p.password, p.cfg.Host)
		if auth == nil {
			return failed("邮件服务器不支持可用的认证方式")
		}
		if err = client.Auth(auth); err != nil {
			return classifySMTPError(err, false)
		}
	}

	if err = client.Mail(p.cfg.From); err != nil {
		return classifySMTPError(err, false)
	}
	for _, rcpt := range p.cfg.To {
		if err = client.Rcpt(rcpt); err != nil {
			return classifySMTPError(err, false)
		}
	}
	w, err := client.Data()
	if err != nil {
		return classifySMTPError(err, false)
	}
	if _, err = w.Write(p.raw); err != nil {
		_ = w.Close()
		return classifySMTPError(err, true)
	}
	if err = w.Close(); err != nil {
		return classifySMTPError(err, true)
	}
	_ = client.Quit()
	return outcome{status: "succeeded", message: "邮件服务器已确认接收，不表示最终送达"}
}

func classifySMTPError(err error, dataSent bool) outcome {
	if errors.Is(err, outbound.ErrDenied) {
		return failed("出站策略拒绝连接")
	}
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &certErr) || errors.As(err, &unknownAuth) || errors.As(err, &hostErr) || errors.As(err, &invalidCert) {
		return failed("邮件服务器证书校验失败")
	}
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		switch {
		case tpErr.Code == 530 || tpErr.Code == 534 || tpErr.Code == 535:
			return failed(fmt.Sprintf("邮件服务器认证失败（SMTP %d），请核对账号与密码", tpErr.Code))
		case tpErr.Code >= 400 && tpErr.Code < 500:
			return outcome{
				status:  "failed",
				message: fmt.Sprintf("邮件服务器临时拒绝（SMTP %d），请稍后检查", tpErr.Code),
				retry:   true,
			}
		case tpErr.Code >= 500 && tpErr.Code < 600:
			return failed(fmt.Sprintf("邮件服务器拒绝接收（SMTP %d），请核对发件人与收件人配置", tpErr.Code))
		}
	}
	if dataSent {
		return uncertain
	}
	return outcome{status: "failed", message: "邮件服务器握手或会话异常，请核对主机、端口与加密方式", retry: true}
}

func isLoopbackHost(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	if lower == "localhost" {
		return true
	}
	ip := net.ParseIP(lower)
	return ip != nil && ip.IsLoopback()
}

func selectSMTPAuth(mechanisms, username, password, host string) smtp.Auth {
	upper := strings.Fields(strings.ToUpper(mechanisms))
	hasPlain := false
	hasLogin := false
	for _, m := range upper {
		switch m {
		case "PLAIN":
			hasPlain = true
		case "LOGIN":
			hasLogin = true
		}
	}
	if hasPlain {
		return smtp.PlainAuth("", username, password, host)
	}
	if hasLogin {
		return &smtpLoginAuth{username: username, password: password, host: host}
	}
	return nil
}

type smtpLoginAuth struct {
	username, password, host string
}

func (a *smtpLoginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("非加密连接拒绝发送认证凭据")
	}
	if server.Name != a.host {
		return "", nil, errors.New("邮件服务器主机名不匹配")
	}
	return "LOGIN", nil, nil
}

func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "user"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "pass"):
		return []byte(a.password), nil
	default:
		return nil, errors.New("邮件服务器认证质询不受支持")
	}
}
