package notification_test

import (
	"testing"

	"hiops/internal/notification"
	"hiops/internal/notification/channelinput"
)

func TestSMTPIntegrationStatusTracksCurrentReceiptPostgres(t *testing.T) {
	f := newFixture(t)
	server := startLocalSMTPServer(t, f.receiver.TLS.Certificates[0], channelinput.SMTPTLSModeStartTLS, smtpFixtureUser, smtpFixturePass, "PLAIN")
	f.status("unconfigured")
	var channel notification.Channel
	input := object{
		"name": "回环邮件状态", "kind": "smtp", "enabled": true, "purposes": []string{"alert"},
		"smtpHost": server.host, "smtpPort": server.port, "smtpTlsMode": "starttls",
		"smtpFrom": smtpFixtureFrom, "smtpTo": []string{smtpFixtureTo1},
		"smtpUsername": smtpFixtureUser, "smtpPassword": smtpFixturePass,
	}
	f.call("POST", channels, admin, "local-create", input, 201, &channel)
	f.status("configured_untested")
	send := func(key, want, state string) string {
		t.Helper()
		id := f.submit(channel, key)
		f.status("configured_untested")
		f.drain(notification.KindWebhook, 1)
		receipt := f.result(id, want)
		if receipt.Revision != channel.Revision || receipt.ChannelID != channel.ID {
			t.Fatal("SMTP test receipt does not match channel revision")
		}
		f.status(state)
		return id
	}
	first := send("local-first", "succeeded", "configured_tested")
	server.permFailRcpt.Store(true)
	send("local-reject", "failed", "test_failed")
	server.permFailRcpt.Store(false)

	// Editing the recipient must invalidate the old failure, retain the write-only
	// credential and never send another mail without an explicit test.
	delete(input, "smtpPassword")
	input["revision"] = channel.Revision
	input["smtpTo"] = []string{smtpFixtureTo2}
	var edited notification.Channel
	f.call("PUT", channels+"/"+channel.ID, admin, "local-edit", input, 200, &edited)
	if edited.Revision != channel.Revision+1 || edited.LastTest != nil || !edited.HasSMTPPassword {
		t.Fatal("old test or wrong credential state after recipient edit")
	}
	f.status("configured_untested")
	f.call("POST", channels+"/"+channel.ID+"/test", admin, "local-stale", object{"revision": channel.Revision}, 409, nil)
	f.drain(notification.KindWebhook, 0)
	channel = edited
	second := send("local-second", "succeeded", "configured_tested")
	got := server.snapshot()
	if len(got) != 2 || got[0].DeliveryID != first || got[1].DeliveryID != second ||
		!got[1].TLSUsed || !got[1].AuthAccepted || len(got[1].RcptTo) != 1 || got[1].RcptTo[0] != smtpFixtureTo2 {
		t.Fatal("accepted SMTP messages differ from the two successful receipts")
	}
}
