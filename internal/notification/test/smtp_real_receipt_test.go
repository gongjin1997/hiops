package notification_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/notification"
	"hiops/internal/notification/channelinput"
	"hiops/internal/notification/message"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

const (
	smtpFixtureUser = "hiops-mailer-fixture"
	smtpFixturePass = "fixture-smtp-secret-marker-9821"
	smtpFixtureFrom = "ops-sender@hiops.local"
	smtpFixtureTo1  = "oncall-primary@hiops.local"
	smtpFixtureTo2  = "oncall-backup@hiops.local"
)

type receivedSMTPMessage struct {
	Mode           string   `json:"mode"`
	TLSUsed        bool     `json:"tlsUsed"`
	AuthMechanism  string   `json:"authMechanism,omitempty"`
	AuthUser       string   `json:"authUser,omitempty"`
	AuthAccepted   bool     `json:"authAccepted"`
	MailFrom       string   `json:"mailFrom"`
	RcptTo         []string `json:"rcptTo"`
	DeliveryID     string   `json:"deliveryId"`
	IdempotencyKey string   `json:"idempotencyKey"`
	Event          string   `json:"event"`
	Purpose        string   `json:"purpose"`
	MessageID      string   `json:"messageId"`
	Subject        string   `json:"subject"`
	Body           string   `json:"body"`
	RawBytes       int      `json:"rawBytes"`
}

type localSMTPServer struct {
	t        *testing.T
	ln       net.Listener
	host     string
	port     int
	mode     string // "none", "starttls", "tls"
	tlsCfg   *tls.Config
	wantUser string
	wantPass string
	authMech string // "PLAIN" or "LOGIN"

	rejectAuth     atomic.Bool
	tempFailData   atomic.Bool
	permFailRcpt   atomic.Bool
	dropDuringData atomic.Bool
	noStartTLS     atomic.Bool
	connCount      atomic.Int32

	mu       sync.Mutex
	messages []receivedSMTPMessage
	wg       sync.WaitGroup
}

func startLocalSMTPServer(t *testing.T, cert tls.Certificate, mode, wantUser, wantPass, authMech string) *localSMTPServer {
	t.Helper()
	if authMech == "" {
		authMech = "PLAIN"
	}
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	var (
		ln  net.Listener
		err error
	)
	if mode == channelinput.SMTPTLSModeTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)
	srv := &localSMTPServer{
		t:        t,
		ln:       ln,
		host:     host,
		port:     port,
		mode:     mode,
		tlsCfg:   tlsCfg,
		wantUser: wantUser,
		wantPass: wantPass,
		authMech: authMech,
	}
	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.connCount.Add(1)
			srv.wg.Add(1)
			go func(c net.Conn) {
				defer srv.wg.Done()
				srv.handleConn(c)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		srv.wg.Wait()
	})
	return srv
}

func (s *localSMTPServer) snapshot() []receivedSMTPMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]receivedSMTPMessage, len(s.messages))
	copy(out, s.messages)
	return out
}

func (s *localSMTPServer) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	_, isTLS := conn.(*tls.Conn)
	r := bufio.NewReader(conn)
	writeLine := func(line string) error {
		_, err := io.WriteString(conn, line+"\r\n")
		return err
	}
	if err := writeLine("220 127.0.0.1 ESMTP local-test-receiver"); err != nil {
		return
	}
	var (
		authMech     string
		authUser     string
		authAccepted bool
		mailFrom     string
		rcptTo       []string
	)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			_ = writeLine("250-127.0.0.1 Hello")
			if s.mode == channelinput.SMTPTLSModeStartTLS && !isTLS && !s.noStartTLS.Load() {
				_ = writeLine("250-STARTTLS")
			}
			if s.wantUser != "" {
				_ = writeLine("250-AUTH " + s.authMech)
			}
			_ = writeLine("250 SIZE 10485760")
		case upper == "STARTTLS":
			if s.mode != channelinput.SMTPTLSModeStartTLS || s.noStartTLS.Load() {
				_ = writeLine("502 Command not implemented")
				continue
			}
			if err := writeLine("220 Ready to start TLS"); err != nil {
				return
			}
			tlsConn := tls.Server(conn, s.tlsCfg)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			isTLS = true
			r = bufio.NewReader(conn)
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			payload := strings.TrimSpace(line[len("AUTH PLAIN"):])
			if payload == "" {
				_ = writeLine("334 ")
				resp, err := r.ReadString('\n')
				if err != nil {
					return
				}
				payload = strings.TrimSpace(resp)
			}
			raw, err := base64.StdEncoding.DecodeString(payload)
			if err != nil {
				_ = writeLine("501 Invalid base64")
				continue
			}
			parts := bytes.Split(raw, []byte{0})
			var u, p string
			if len(parts) == 3 {
				u, p = string(parts[1]), string(parts[2])
			}
			if s.rejectAuth.Load() || u != s.wantUser || p != s.wantPass {
				_ = writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			authMech, authUser, authAccepted = "PLAIN", u, true
			_ = writeLine("235 2.7.0 Authentication successful")
		case upper == "AUTH LOGIN":
			_ = writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			uLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			_ = writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			pLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			uBytes, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(uLine))
			pBytes, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pLine))
			u, p := string(uBytes), string(pBytes)
			if s.rejectAuth.Load() || u != s.wantUser || p != s.wantPass {
				_ = writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			authMech, authUser, authAccepted = "LOGIN", u, true
			_ = writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			if s.wantUser != "" && !authAccepted {
				_ = writeLine("530 5.7.0 Authentication required")
				continue
			}
			mailFrom = extractAngleAddr(line[len("MAIL FROM:"):])
			rcptTo = nil
			_ = writeLine("250 2.1.0 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			if s.permFailRcpt.Load() {
				_ = writeLine("550 5.1.1 Mailbox unavailable")
				continue
			}
			rcptTo = append(rcptTo, extractAngleAddr(line[len("RCPT TO:"):]))
			_ = writeLine("250 2.1.5 OK")
		case upper == "DATA":
			if err := writeLine("354 End data with <CR><LF>.<CR><LF>"); err != nil {
				return
			}
			var rawBuf bytes.Buffer
			for {
				dLine, err := r.ReadString('\n')
				if err != nil {
					return
				}
				trimmed := strings.TrimRight(dLine, "\r\n")
				if trimmed == "." {
					break
				}
				if strings.HasPrefix(trimmed, "..") {
					trimmed = trimmed[1:]
				}
				rawBuf.WriteString(trimmed)
				rawBuf.WriteString("\r\n")
			}
			if s.dropDuringData.Load() {
				return
			}
			if s.tempFailData.Load() {
				_ = writeLine("451 4.7.1 Temporary local problem")
				continue
			}
			rec := parseReceivedSMTP(s.mode, isTLS, authMech, authUser, authAccepted, mailFrom, rcptTo, rawBuf.Bytes())
			s.mu.Lock()
			s.messages = append(s.messages, rec)
			s.mu.Unlock()
			_ = writeLine("250 2.0.0 OK queued")
		case upper == "RSET":
			mailFrom, rcptTo = "", nil
			_ = writeLine("250 2.0.0 OK")
		case upper == "NOOP":
			_ = writeLine("250 2.0.0 OK")
		case upper == "QUIT":
			_ = writeLine("221 2.0.0 Bye")
			return
		default:
			_ = writeLine("500 Unrecognized command")
		}
	}
}

func extractAngleAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if start := strings.IndexByte(s, '<'); start >= 0 {
		if end := strings.IndexByte(s[start+1:], '>'); end >= 0 {
			return s[start+1 : start+1+end]
		}
	}
	return s
}

func parseReceivedSMTP(mode string, tlsUsed bool, authMech, authUser string, authOK bool, from string, to []string, raw []byte) receivedSMTPMessage {
	rec := receivedSMTPMessage{
		Mode:          mode,
		TLSUsed:       tlsUsed,
		AuthMechanism: authMech,
		AuthUser:      authUser,
		AuthAccepted:  authOK,
		MailFrom:      from,
		RcptTo:        append([]string(nil), to...),
		RawBytes:      len(raw),
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return rec
	}
	dec := new(mime.WordDecoder)
	subj, err := dec.DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		subj = parsed.Header.Get("Subject")
	}
	rec.Subject = subj
	rec.DeliveryID = parsed.Header.Get("X-Hiops-Delivery")
	rec.IdempotencyKey = parsed.Header.Get("X-Hiops-Idempotency-Key")
	rec.Event = parsed.Header.Get("X-Hiops-Event")
	rec.Purpose = parsed.Header.Get("X-Hiops-Purpose")
	rec.MessageID = parsed.Header.Get("Message-ID")
	var bodyBytes []byte
	if strings.EqualFold(strings.TrimSpace(parsed.Header.Get("Content-Transfer-Encoding")), "quoted-printable") {
		bodyBytes, _ = io.ReadAll(quotedprintable.NewReader(parsed.Body))
	} else {
		bodyBytes, _ = io.ReadAll(parsed.Body)
	}
	rec.Body = strings.ReplaceAll(string(bodyBytes), "\r\n", "\n")
	return rec
}

func TestNotificationSMTPMigration185UpgradeAndReplayPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	all := app.SchemaMigrations()
	idx := slices.IndexFunc(all, func(m store.Migration) bool { return m.Version == 185 })
	if idx < 1 || all[idx].PerEnvironment || all[idx-1].Version != 184 {
		t.Fatalf("unexpected migration 185 position idx=%d", idx)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = store.ApplyMigrations(ctx, tx, all[:idx]); err != nil {
		t.Fatal(err)
	}
	var beforeChecksumDigest string
	if err = tx.QueryRowContext(ctx, `SELECT md5(string_agg(version::text||':'||checksum,',' ORDER BY version)) FROM store_schema_versions WHERE version<185`).Scan(&beforeChecksumDigest); err != nil {
		t.Fatal(err)
	}
	// Before 185, kind='smtp' must be rejected by the migration-180 CHECK constraint.
	if _, err = tx.ExecContext(ctx, `SAVEPOINT sp_pre185`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes) VALUES('pre','旧邮件','pre','smtp',false,'{}')`); err == nil {
		t.Fatal("expected smtp rejected prior to migration 185")
	}
	if _, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT sp_pre185`); err != nil {
		t.Fatal(err)
	}
	// Apply 185 and replay DDL idempotently.
	if err = store.ApplyMigrations(ctx, tx, all); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, notification.SMTPSchema); err != nil {
		t.Fatal(err)
	}
	var afterChecksumDigest string
	if err = tx.QueryRowContext(ctx, `SELECT md5(string_agg(version::text||':'||checksum,',' ORDER BY version)) FROM store_schema_versions WHERE version<185`).Scan(&afterChecksumDigest); err != nil {
		t.Fatal(err)
	}
	if beforeChecksumDigest != afterChecksumDigest {
		t.Fatal("migration 185 altered earlier migration checksums")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes) VALUES('post','邮件渠道','post','smtp',false,'{}')`); err != nil {
		t.Fatalf("expected smtp insert allowed after migration 185: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationU03OwnershipBindingAndLocalRealReceiptsPostgres(t *testing.T) {
	f := newFixture(t)
	smtpSrv := startLocalSMTPServer(t, f.receiver.TLS.Certificates[0], channelinput.SMTPTLSModeStartTLS, smtpFixtureUser, smtpFixturePass, "PLAIN")

	// Add an environment admin user (manage level) to verify full RBAC matrix on schedule bindings.
	f.exec(`INSERT INTO iam_users(id,username,name,password_hash) VALUES('envadmin','envadmin','环境管理员','fixture');
 INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES('main','envadmin','admin','manage')`)
	f.exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'envadmin',clock_timestamp()+interval '1 hour')`, store.TokenDigest("fixture-envadmin"))

	// Configure site metadata & external URL so rendered links and site footer are verified end-to-end.
	f.exec(`INSERT INTO system_settings(key,category,value) VALUES
 ('site.name','site','"华东验收中心"'),
 ('site.timezone','site','"Asia/Shanghai"'),
 ('server.external_url','runtime','"https://ops.hiops.local"')
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`)

	// 1. Ownership check: legacy approval tables do not affect platform notify status; k8sCluster stays per-environment.
	f.exec(`INSERT INTO approval_notification_channels(id,project_id,kind,name,enabled,secret_enc) VALUES('legacy-ch','main','webhook','旧审批渠道',true,decode('aa','hex'));
 INSERT INTO approval_webhook_deliveries(id,project_id,channel_id,approval_type,approval_id,event,target_url,status) VALUES('legacy-del','main','legacy-ch','change','a','created','redacted','failed')`)
	f.status("unconfigured")
	f.call("GET", system+"/integrations/k8s_cluster", admin, "", nil, 404, nil)

	// 2. Permission boundaries on platform channel management.
	f.call("GET", channels, "", "", nil, 401, nil)
	f.call("GET", channels, "readuser", "", nil, 403, nil)
	f.call("GET", channels, "operator", "", nil, 403, nil)
	f.call("GET", channels, "envadmin", "", nil, 403, nil)
	f.call("POST", channels, "envadmin", "denied-create", object{"name": "越权", "kind": "smtp"}, 403, nil)

	// 3. Create both signed HTTPS Webhook and authenticated STARTTLS SMTP channels on loopback.
	whChannel := f.create("本机回环 Webhook", "alert", "task")
	var smtpChannel notification.Channel
	smtpCreateResp := f.call("POST", channels, admin, "create-smtp-main", object{
		"name":         "本机回环 SMTP",
		"kind":         "smtp",
		"enabled":      true,
		"purposes":     []string{"alert", "task"},
		"smtpHost":     smtpSrv.host,
		"smtpPort":     smtpSrv.port,
		"smtpTlsMode":  "starttls",
		"smtpFrom":     smtpFixtureFrom,
		"smtpTo":       []string{smtpFixtureTo1, smtpFixtureTo2},
		"smtpUsername": smtpFixtureUser,
		"smtpPassword": smtpFixturePass,
	}, 201, &smtpChannel)
	if strings.Contains(smtpCreateResp.Body.String(), smtpFixturePass) {
		t.Fatal("smtp password leaked in create response")
	}
	wantSMTPTarget := net.JoinHostPort(smtpSrv.host, strconv.Itoa(smtpSrv.port))
	if smtpChannel.ID == "" || smtpChannel.Kind != "smtp" || smtpChannel.URLHost != wantSMTPTarget || !smtpChannel.HasURL || smtpChannel.HasSigningSecret || !smtpChannel.HasSMTPPassword || smtpChannel.SMTPTLSMode != "starttls" || smtpChannel.SMTPFrom != smtpFixtureFrom || len(smtpChannel.SMTPTo) != 2 {
		t.Fatalf("unexpected smtp channel view: %+v", smtpChannel)
	}
	f.status("configured_untested")

	// 4. Environment candidate projection hides all host, email, username, and password details.
	for _, p := range []string{"alert", "task"} {
		optResp := f.call("GET", options+p, "readuser", "", nil, 200, nil)
		body := optResp.Body.String()
		for _, forbidden := range []string{smtpFixturePass, smtpFixtureUser, smtpFixtureFrom, smtpFixtureTo1, smtpFixtureTo2, "127.0.0.1", "hasSmtpPassword", "hasSigningSecret", "urlHost"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("notification-options leaked %q: %s", forbidden, body)
			}
		}
		var opts notification.NotificationOptions
		if err := json.Unmarshal(optResp.Body.Bytes(), &opts); err != nil {
			t.Fatal(err)
		}
		if len(opts.Items) != 2 {
			t.Fatalf("purpose=%s expected 2 options (webhook+smtp), got %+v", p, opts.Items)
		}
	}

	// 5. Test send on BOTH Webhook and SMTP and reconcile 202 testId == DB delivery == received headers/body == receipt.
	whTestID := f.submit(whChannel, "test-wh-1")
	smtpTestID := f.submit(smtpChannel, "test-smtp-1")
	f.drain(notification.KindWebhook, 2)
	whReceipt := f.result(whTestID, "succeeded")
	smtpReceipt := f.result(smtpTestID, "succeeded")
	f.status("configured_tested")

	if !strings.Contains(whReceipt.Message, "已确认接收") || !strings.Contains(smtpReceipt.Message, "邮件服务器已确认接收") {
		t.Fatalf("unexpected test receipt messages: wh=%q smtp=%q", whReceipt.Message, smtpReceipt.Message)
	}

	// Verify DB delivery records match receipts 1:1.
	type dbDeliveryRow struct {
		ID              string `json:"id"`
		Purpose         string `json:"purpose"`
		Event           string `json:"event"`
		ChannelID       string `json:"channelId"`
		ChannelRevision int64  `json:"channelRevision"`
		RequestID       string `json:"requestId"`
		Status          string `json:"status"`
		Attempts        int    `json:"attempts"`
		Message         string `json:"message"`
	}
	loadDelivery := func(id string) dbDeliveryRow {
		t.Helper()
		var row dbDeliveryRow
		if err := f.s.DB.QueryRow(`SELECT id,purpose,event,channel_id,channel_revision,request_id,status,attempts,message FROM notification_deliveries WHERE id=$1`, id).
			Scan(&row.ID, &row.Purpose, &row.Event, &row.ChannelID, &row.ChannelRevision, &row.RequestID, &row.Status, &row.Attempts, &row.Message); err != nil {
			t.Fatalf("load delivery %s: %v", id, err)
		}
		return row
	}
	whTestRow := loadDelivery(whTestID)
	smtpTestRow := loadDelivery(smtpTestID)
	if whTestRow.RequestID != whReceipt.RequestID || smtpTestRow.RequestID != smtpReceipt.RequestID || smtpTestRow.Status != "succeeded" || smtpTestRow.Attempts != 1 {
		t.Fatalf("test delivery DB/receipt mismatch wh=%+v smtp=%+v", whTestRow, smtpTestRow)
	}

	smtpMsgs := smtpSrv.snapshot()
	if len(smtpMsgs) != 1 {
		t.Fatalf("expected 1 received smtp test email, got %d", len(smtpMsgs))
	}
	testMail := smtpMsgs[0]
	if !testMail.TLSUsed || !testMail.AuthAccepted || testMail.AuthMechanism != "PLAIN" || testMail.MailFrom != smtpFixtureFrom ||
		!slices.Equal(testMail.RcptTo, []string{smtpFixtureTo1, smtpFixtureTo2}) ||
		testMail.DeliveryID != smtpTestID || testMail.IdempotencyKey != smtpTestID ||
		testMail.MessageID != fmt.Sprintf("<hiops-%s@hiops.local>", smtpTestID) ||
		testMail.Event != "test" || testMail.Purpose != "test" ||
		testMail.Subject != "【Hand Infra OPS】通知渠道测试" ||
		!strings.Contains(testMail.Body, "渠道：本机回环 SMTP") ||
		!strings.Contains(testMail.Body, "收到这条消息说明渠道可用，不需要回复。") ||
		!strings.Contains(testMail.Body, "来自 Hand Infra OPS · 华东验收中心") {
		t.Fatalf("unexpected received smtp test mail: %+v", testMail)
	}
	f.mu.Lock()
	if len(f.deliveries) != 1 || f.deliveries[0] != whTestID {
		t.Fatalf("webhook test delivery mismatch: got %v want %s", f.deliveries, whTestID)
	}
	f.mu.Unlock()

	// 6. Service Check alert binding (permissions + triggered + recovered to BOTH Webhook and SMTP).
	checkPath, healthy := f.check()
	checkBindRoute := checkPath + "/notification-binding"
	f.call("PUT", checkBindRoute, "readuser", "chk-deny-read", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"triggered", "recovered"}}, 403, nil)
	f.call("PUT", strings.Replace(checkBindRoute, "/main/", "/other/", 1), admin, "chk-deny-env", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"triggered", "recovered"}}, 404, nil)
	var checkBinding notification.NotificationBinding
	f.call("PUT", checkBindRoute, "operator", "chk-bind-both", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"triggered", "recovered"}}, 200, &checkBinding)
	if checkBinding.Revision != 1 || len(checkBinding.ChannelIDs) != 2 {
		t.Fatalf("unexpected check binding: %+v", checkBinding)
	}
	// Trigger alert failure -> both Webhook & SMTP receive triggered.
	f.call("POST", checkPath+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 2)
	// Recover alert -> both Webhook & SMTP receive recovered.
	healthy.Store(true)
	f.call("POST", checkPath+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 2)

	// 7. Scheduled workflow task binding (RBAC: non-owner operator 403, envadmin 200; succeeded & failed to BOTH).
	schedPath := f.schedule()
	schedBindRoute := schedPath + "/notification-binding"
	f.call("PUT", schedBindRoute, "operator", "sched-deny-nonowner", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"succeeded", "failed"}}, 403, nil)
	f.call("PUT", schedBindRoute, "readuser", "sched-deny-read", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"succeeded", "failed"}}, 403, nil)
	f.call("PUT", strings.Replace(schedBindRoute, "/main/", "/other/", 1), admin, "sched-deny-env", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"succeeded", "failed"}}, 404, nil)
	var schedBinding notification.NotificationBinding
	f.call("PUT", schedBindRoute, "envadmin", "sched-bind-both", object{"revision": 0, "channelIds": []string{whChannel.ID, smtpChannel.ID}, "events": []string{"succeeded", "failed"}}, 200, &schedBinding)
	if schedBinding.Revision != 1 || len(schedBinding.ChannelIDs) != 2 {
		t.Fatalf("unexpected schedule binding: %+v", schedBinding)
	}
	okRun := f.start(schedPath)
	f.finish(okRun, "approve")
	f.drain(notification.KindWebhook, 2)
	failRun := f.start(schedPath)
	f.finish(failRun, "reject")
	f.drain(notification.KindWebhook, 2)

	// 8. Reconcile ALL 10 deliveries (5 Webhook + 5 SMTP): test, triggered, recovered, succeeded, failed.
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='succeeded'`, 10)
	allSMTP := smtpSrv.snapshot()
	if len(allSMTP) != 5 {
		t.Fatalf("expected 5 smtp messages (test,triggered,recovered,succeeded,failed), got %d", len(allSMTP))
	}
	wantEvents := []string{"test", "triggered", "recovered", "succeeded", "failed"}
	gotSMTPEvents := make([]string, 0, len(allSMTP))
	for _, m := range allSMTP {
		gotSMTPEvents = append(gotSMTPEvents, m.Event)
		row := loadDelivery(m.DeliveryID)
		if row.ChannelID != smtpChannel.ID || row.Event != m.Event || row.Purpose != m.Purpose || row.Status != "succeeded" {
			t.Fatalf("smtp delivery %s DB mismatch: mail=%+v db=%+v", m.DeliveryID, m, row)
		}
		if strings.Contains(m.Body, smtpFixturePass) || strings.Contains(m.Body, signing) {
			t.Fatal("secret leaked into SMTP body")
		}
	}
	if !slices.Equal(gotSMTPEvents, wantEvents) {
		t.Fatalf("smtp events=%v want=%v", gotSMTPEvents, wantEvents)
	}
	// Verify links & content on alert and task emails.
	if !strings.Contains(allSMTP[1].Subject, "服务检查告警") || !strings.Contains(allSMTP[1].Body, "https://ops.hiops.local/console/env/main/monitor/checks?check=") {
		t.Fatalf("alert triggered smtp content incomplete: %+v", allSMTP[1])
	}
	if !strings.Contains(allSMTP[2].Subject, "服务检查恢复") || !strings.Contains(allSMTP[2].Body, "已恢复") {
		t.Fatalf("alert recovered smtp content incomplete: %+v", allSMTP[2])
	}
	if !strings.Contains(allSMTP[3].Subject, "定时任务成功") || !strings.Contains(allSMTP[3].Body, "https://ops.hiops.local/console/env/main/release/workflows/runs/"+okRun.WorkflowRunID) {
		t.Fatalf("task succeeded smtp content incomplete: %+v", allSMTP[3])
	}
	if !strings.Contains(allSMTP[4].Subject, "定时任务失败") || !strings.Contains(allSMTP[4].Body, "https://ops.hiops.local/console/env/main/release/workflows/runs/"+failRun.WorkflowRunID) || !strings.Contains(allSMTP[4].Body, "review") {
		t.Fatalf("task failed smtp content incomplete: %+v", allSMTP[4])
	}

	f.mu.Lock()
	whDeliveries := append([]string(nil), f.deliveries...)
	whBodies := append([][]byte(nil), f.bodies...)
	whEvents := append([]string(nil), f.events...)
	f.mu.Unlock()
	if !slices.Equal(whEvents, wantEvents) || len(whDeliveries) != 5 {
		t.Fatalf("webhook events=%v deliveries=%v", whEvents, whDeliveries)
	}
	type sanitizedWebhookRec struct {
		DeliveryID string           `json:"deliveryId"`
		Event      string           `json:"event"`
		Purpose    string           `json:"purpose"`
		Envelope   message.Envelope `json:"envelope"`
		DBRow      dbDeliveryRow    `json:"dbRow"`
	}
	whEvidence := make([]sanitizedWebhookRec, 0, len(whDeliveries))
	for i, did := range whDeliveries {
		row := loadDelivery(did)
		var env message.Envelope
		if err := json.Unmarshal(whBodies[i], &env); err != nil {
			t.Fatal(err)
		}
		if row.ChannelID != whChannel.ID || row.Event != env.Event || row.Status != "succeeded" || env.DeliveryID != did {
			t.Fatalf("webhook delivery %s DB/body mismatch: db=%+v env=%+v", did, row, env)
		}
		whEvidence = append(whEvidence, sanitizedWebhookRec{
			DeliveryID: did,
			Event:      env.Event,
			Purpose:    env.Purpose,
			Envelope:   env,
			DBRow:      row,
		})
	}

	// Optional sanitized evidence export when HIOPS_U03_EVIDENCE_DIR is set during acceptance capture.
	if dir := strings.TrimSpace(os.Getenv("HIOPS_U03_EVIDENCE_DIR")); dir != "" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		type sanitizedSMTPRec struct {
			Mode          string        `json:"mode"`
			TLSUsed       bool          `json:"tlsUsed"`
			AuthMechanism string        `json:"authMechanism"`
			AuthAccepted  bool          `json:"authAccepted"`
			RecipientCnt  int           `json:"recipientCount"`
			DeliveryID    string        `json:"deliveryId"`
			MessageID     string        `json:"messageId"`
			Event         string        `json:"event"`
			Purpose       string        `json:"purpose"`
			Subject       string        `json:"subject"`
			Body          string        `json:"body"`
			DBRow         dbDeliveryRow `json:"dbRow"`
		}
		smtpEvidence := make([]sanitizedSMTPRec, 0, len(allSMTP))
		for _, m := range allSMTP {
			smtpEvidence = append(smtpEvidence, sanitizedSMTPRec{
				Mode:          m.Mode,
				TLSUsed:       m.TLSUsed,
				AuthMechanism: m.AuthMechanism,
				AuthAccepted:  m.AuthAccepted,
				RecipientCnt:  len(m.RcptTo),
				DeliveryID:    m.DeliveryID,
				MessageID:     m.MessageID,
				Event:         m.Event,
				Purpose:       m.Purpose,
				Subject:       m.Subject,
				Body:          m.Body,
				DBRow:         loadDelivery(m.DeliveryID),
			})
		}
		bundle := map[string]any{
			"verifiedAt":  time.Now().UTC().Format(time.RFC3339),
			"environment": "isolated-postgres-16.16 + local-loopback-smtp-starttls + local-loopback-https-webhook",
			"ownership": map[string]any{
				"legacyApprovalTablesIgnored": true,
				"platformK8sClusterStatus":    404,
				"finalNotifyIntegrationState": "configured_tested",
			},
			"permissions": map[string]any{
				"platformChannelsAnon":      401,
				"platformChannelsRead":      403,
				"platformChannelsOperator":  403,
				"platformChannelsEnvAdmin":  403,
				"checkBindingRead":          403,
				"checkBindingCrossEnv":      404,
				"checkBindingOperator":      200,
				"scheduleBindingNonOwnerOp": 403,
				"scheduleBindingRead":       403,
				"scheduleBindingCrossEnv":   404,
				"scheduleBindingEnvAdmin":   200,
			},
			"testReceipts": map[string]any{
				"webhook": whReceipt,
				"smtp":    smtpReceipt,
			},
			"webhookDeliveries": whEvidence,
			"smtpDeliveries":    smtpEvidence,
		}
		rawEvidence, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{smtpFixturePass, smtpFixtureUser, signing, "fixture-hook-marker", "fixture-query-marker"} {
			if bytes.Contains(rawEvidence, []byte(secret)) {
				t.Fatalf("evidence bundle leaked sensitive value %q", secret)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "u03-live-receipt-evidence.json"), rawEvidence, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNotificationSMTPModesErrorsPolicyAndKeyringPostgres(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	oldLog := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldLog)

	// 1. Implicit TLS (SMTPS) + AUTH LOGIN + Plaintext loopback (none) servers.
	smtpsSrv := startLocalSMTPServer(t, f.receiver.TLS.Certificates[0], channelinput.SMTPTLSModeTLS, smtpFixtureUser, smtpFixturePass, "LOGIN")
	plainSrv := startLocalSMTPServer(t, f.receiver.TLS.Certificates[0], channelinput.SMTPTLSModeNone, "", "", "PLAIN")

	var smtpsCh, plainCh notification.Channel
	f.call("POST", channels, admin, "create-smtps", object{
		"name":         "隐式TLS邮件",
		"kind":         "smtp",
		"enabled":      true,
		"purposes":     []string{"alert"},
		"smtpHost":     smtpsSrv.host,
		"smtpPort":     smtpsSrv.port,
		"smtpTlsMode":  "tls",
		"smtpFrom":     smtpFixtureFrom,
		"smtpTo":       []string{smtpFixtureTo1},
		"smtpUsername": smtpFixtureUser,
		"smtpPassword": smtpFixturePass,
	}, 201, &smtpsCh)
	f.call("POST", channels, admin, "create-plain", object{
		"name":        "回环无加密邮件",
		"kind":        "smtp",
		"enabled":     true,
		"purposes":    []string{"alert"},
		"smtpHost":    plainSrv.host,
		"smtpPort":    plainSrv.port,
		"smtpTlsMode": "none",
		"smtpFrom":    smtpFixtureFrom,
		"smtpTo":      []string{smtpFixtureTo1},
	}, 201, &plainCh)

	idTLS := f.submit(smtpsCh, "t-smtps")
	idPlain := f.submit(plainCh, "t-plain")
	f.drain(notification.KindWebhook, 2)
	f.result(idTLS, "succeeded")
	f.result(idPlain, "succeeded")
	if got := smtpsSrv.snapshot(); len(got) != 1 || !got[0].TLSUsed || got[0].AuthMechanism != "LOGIN" || got[0].DeliveryID != idTLS {
		t.Fatalf("unexpected SMTPS receipt: %+v", got)
	}
	if got := plainSrv.snapshot(); len(got) != 1 || got[0].TLSUsed || got[0].DeliveryID != idPlain {
		t.Fatalf("unexpected plain SMTP receipt: %+v", got)
	}

	// 2. SMTP 535 auth rejection: fails immediately with safe numeric code, no retry, zero credential leak.
	smtpsSrv.rejectAuth.Store(true)
	idAuthFail := f.submit(smtpsCh, "t-auth-535")
	f.drain(notification.KindWebhook, 1)
	authRes := f.result(idAuthFail, "failed")
	if !strings.Contains(authRes.Message, "SMTP 535") || strings.Contains(authRes.Message, smtpFixturePass) {
		t.Fatalf("unexpected 535 receipt: %+v", authRes)
	}
	f.drain(notification.KindWebhook, 0)
	smtpsSrv.rejectAuth.Store(false)

	// 3. SMTP 451 transient error on business alert retries 3 attempts with same delivery ID; 550 does not retry.
	checkPath, _ := f.check()
	f.bind(checkPath, plainCh.ID, []string{"triggered"}, "operator")
	plainSrv.tempFailData.Store(true)
	f.call("POST", checkPath+"/run", "operator", "", nil, 200, nil)
	for i := range 3 {
		f.drain(notification.KindWebhook, 1)
		if i < 2 {
			f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='queued' AND external_ref IS NULL`, 1)
			f.exec(`UPDATE scheduler_tasks SET run_after=clock_timestamp() WHERE kind='notification.webhook' AND state='queued'`)
		}
	}
	f.drain(notification.KindWebhook, 0)
	var failCount int
	if err := f.s.DB.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1 AND purpose='alert' AND status='failed' AND attempts=3 AND message LIKE '%SMTP 451%'`, plainCh.ID).Scan(&failCount); err != nil || failCount != 1 {
		t.Fatalf("expected 1 failed 451 delivery with 3 attempts, got count=%d err=%v", failCount, err)
	}
	plainSrv.tempFailData.Store(false)

	// 4. SMTP 550 permanent recipient rejection on test -> failed immediately, 1 attempt.
	plainSrv.permFailRcpt.Store(true)
	id550 := f.submit(plainCh, "t-550")
	f.drain(notification.KindWebhook, 1)
	r550 := f.result(id550, "failed")
	if !strings.Contains(r550.Message, "SMTP 550") {
		t.Fatalf("unexpected 550 receipt: %+v", r550)
	}
	plainSrv.permFailRcpt.Store(false)

	// 5. Connection drop during DATA -> unknown/reconcile, zero duplicate resend.
	plainSrv.dropDuringData.Store(true)
	idDrop := f.submit(plainCh, "t-drop-data")
	f.drain(notification.KindWebhook, 1)
	f.result(idDrop, "unknown")
	f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='reconcile'`, 1)
	f.drain(notification.KindWebhook, 0)
	plainSrv.dropDuringData.Store(false)

	// 6. TLS hostname mismatch (localhost vs 127.0.0.1 cert) rejected before SMTP commands.
	f.call("PUT", system+"/settings/security", admin, "", object{"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1", "::1"}, "auditRetentionDays": 180}, 200, nil)
	var badTLSCh notification.Channel
	f.call("POST", channels, admin, "create-bad-tls", object{
		"name":        "证书不匹配邮件",
		"kind":        "smtp",
		"enabled":     true,
		"purposes":    []string{"alert"},
		"smtpHost":    "localhost",
		"smtpPort":    smtpsSrv.port,
		"smtpTlsMode": "tls",
		"smtpFrom":    smtpFixtureFrom,
		"smtpTo":      []string{smtpFixtureTo1},
	}, 201, &badTLSCh)
	idBadTLS := f.submit(badTLSCh, "t-bad-tls")
	f.drain(notification.KindWebhook, 1)
	badTLSRes := f.result(idBadTLS, "failed")
	if !strings.Contains(badTLSRes.Message, "证书校验失败") {
		t.Fatalf("expected TLS cert verification failure, got %+v", badTLSRes)
	}

	// 7. Outbound allowlist revocation blocks both new SMTP create (422) and queued test delivery.
	beforeConns := plainSrv.connCount.Load()
	f.policy(false)
	f.call("POST", channels, admin, "smtp-blocked-save", object{
		"name":        "策略拒绝邮件",
		"kind":        "smtp",
		"enabled":     true,
		"purposes":    []string{"alert"},
		"smtpHost":    plainSrv.host,
		"smtpPort":    plainSrv.port,
		"smtpTlsMode": "none",
		"smtpFrom":    smtpFixtureFrom,
		"smtpTo":      []string{smtpFixtureTo1},
	}, 422, nil)
	idDenied := f.submit(plainCh, "t-policy-denied")
	f.drain(notification.KindWebhook, 1)
	deniedRes := f.result(idDenied, "failed")
	if !strings.Contains(deniedRes.Message, "出站策略") {
		t.Fatalf("expected outbound policy refusal, got %+v", deniedRes)
	}
	if plainSrv.connCount.Load() != beforeConns {
		t.Fatal("revoked outbound policy still connected to SMTP receiver")
	}

	// 8. Secret redaction across DB tables and server logs + keyring rotation for SMTP url_enc & signing_enc.
	for _, query := range []string{
		`SELECT row_to_json(a)::text FROM audit_platform_logs a WHERE action LIKE 'notification.%'`,
		`SELECT convert_from(response_body,'UTF8')||scope_key||idem_key FROM api_idempotency_keys WHERE scope_key LIKE 'atomic:%'`,
		`SELECT row_to_json(d)::text FROM notification_deliveries d`,
		`SELECT row_to_json(t)::text FROM scheduler_tasks t WHERE kind='notification.webhook'`,
	} {
		rows, err := f.s.DB.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var raw string
			if err = rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(raw, smtpFixturePass) {
				t.Fatalf("smtp password persisted in %s", query)
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
	}
	if strings.Contains(logs.String(), smtpFixturePass) {
		t.Fatal("smtp password leaked in server logs")
	}

	// Keyring rotation from k1 -> k2 must re-encrypt SMTP target & password seamlessly.
	k1, k2 := strings.Repeat("38", 32), strings.Repeat("4c", 32)
	both, err := keyring.New("k2", map[string]string{"k1": k1, "k2": k2}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rotate.RotateAll(t.Context(), f.s.DB, both, "main", 2); err != nil {
		t.Fatal(err)
	}
	fresh, err := keyring.New("k2", map[string]string{"k2": k2}, "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := rotate.VerifyAll(t.Context(), f.s.DB, fresh, "main")
	if err != nil || report.FailedCount != 0 || report.LegacyCount != 0 {
		t.Fatalf("smtp keyring verify failed: %+v err=%v", report, err)
	}
	var plainSigningIsNull bool
	if err := f.s.DB.QueryRow(`SELECT signing_enc IS NULL FROM notification_channels WHERE id=$1`, plainCh.ID).Scan(&plainSigningIsNull); err != nil || !plainSigningIsNull {
		t.Fatalf("rotation corrupted NULL signing_enc on unauthenticated channel: isNull=%t err=%v", plainSigningIsNull, err)
	}
	var urlEnc, passEnc []byte
	if err := f.s.DB.QueryRow(`SELECT url_enc,signing_enc FROM notification_channels WHERE id=$1`, smtpsCh.ID).Scan(&urlEnc, &passEnc); err != nil {
		t.Fatal(err)
	}
	rawCfg, err := fresh.Open("notification-url:"+smtpsCh.ID, urlEnc)
	if err != nil {
		t.Fatal(err)
	}
	rawPass, err := fresh.Open("notification-signing:"+smtpsCh.ID, passEnc)
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := channelinput.DecodeSMTPTarget(string(rawCfg))
	if !ok || cfg.Host != smtpsSrv.host || cfg.Port != smtpsSrv.port || string(rawPass) != smtpFixturePass {
		t.Fatalf("rotated smtp material mismatch: cfg=%+v ok=%t", cfg, ok)
	}
}
