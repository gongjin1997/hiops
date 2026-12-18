package environment_test

import (
	"context"
	"slices"
	"testing"

	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/testkit"
)

func TestRefreshRuntimeSettingsPicksUpOtherProcessChanges(t *testing.T) {
	t.Cleanup(func() {
		httpx.SetSensitiveLogWords(nil)
		salt.ConfigureSaltErrorKeywords("")
	})
	db := testkit.Postgres(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS system_settings (key text PRIMARY KEY, value jsonb NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	// Another process saved new words; this process still has the defaults.
	if _, err := db.Exec(`INSERT INTO system_settings(key, value) VALUES ($1, '["password","farmToken"]'), ($2, '["Minion Did Not Return"]')`,
		environment.SettingSensitiveWords, environment.SettingSaltErrorKeywords); err != nil {
		t.Fatal(err)
	}
	if err := environment.RefreshRuntimeSettings(ctx, db); err != nil {
		t.Fatal(err)
	}
	if words := httpx.CurrentSensitiveLogWords(); !slices.Contains(words, "farmToken") {
		t.Fatalf("sensitive words not refreshed: %v", words)
	}
	if kw := salt.CurrentSaltErrorKeywords(); !slices.Contains(kw, "minion did not return") {
		t.Fatalf("salt keywords not refreshed: %v", kw)
	}

	// A failed read keeps what is in effect instead of falling back to the defaults.
	_ = db.Close()
	if err := environment.RefreshRuntimeSettings(ctx, db); err == nil {
		t.Fatal("refresh on a closed database should report the error")
	}
	if words := httpx.CurrentSensitiveLogWords(); !slices.Contains(words, "farmToken") {
		t.Fatalf("failed refresh dropped configured words: %v", words)
	}
}
