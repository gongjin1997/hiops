package legacyappmodel

import (
	"strings"
	"testing"

	"liveops/internal/legacyobject"
)

func TestABCDAllTenBuiltinStepsAndRemoteSendAPICompileAndSecurityGuards(t *testing.T) {
	// A-01: All 10 built-in ScriptSteps (5) + FileSteps (5) compile into safe POSIX scripts.
	cases := []struct {
		name      string
		step      document
		wantInCmd string
	}{
		{"addGroup", document{"stepName": "g1", "stepType": "addGroup", "groupName": "appops", "gid": "2001"}, "groupadd -g '2001' 'appops'"},
		{"delGroup", document{"stepName": "g2", "stepType": "delGroup", "groupName": "appops"}, "groupdel 'appops'"},
		{"addUser", document{"stepName": "u1", "stepType": "addUser", "userName": "appuser", "password": "secret-val", "groupName": "appops"}, "chpasswd"},
		{"delUser", document{"stepName": "u2", "stepType": "delUser", "userName": "appuser"}, "userdel -r 'appuser'"},
		{"updateUser", document{"stepName": "u3", "stepType": "updateUser", "userName": "appuser", "password": "new-pass", "groupName": "appops"}, "usermod -g 'appops' 'appuser'"},
		{"copyFile", document{"stepName": "f1", "stepType": "copyFile", "fileParams": []any{map[string]any{"srcPath": "/opt/a.conf", "destPath": "/opt/b.conf"}}}, "cp -af '/opt/a.conf' '/opt/b.conf'"},
		{"deleteFile", document{"stepName": "f2", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/tmp/app-cache/old.tmp"}}}, "rm -rf -- '/tmp/app-cache/old.tmp'"},
		{"sedProfile", document{"stepName": "f3", "stepType": "sedProfile", "fileParams": []any{map[string]any{"filePath": "/opt/app/app.env", "oldStr": "DEBUG=true", "newStr": "DEBUG=false"}}}, "DEBUG=false"},
		{"uncompress", document{"stepName": "f4", "stepType": "uncompress", "fileParams": []any{map[string]any{"filePath": "/opt/pkg.tar.gz", "destPath": "/opt/release"}}}, "unsafe tar path"},
		{"updatePermissions", document{"stepName": "f5", "stepType": "updatePermissions", "fileParams": []any{map[string]any{"filePath": "/opt/app/bin", "mode": "0750", "owner": "appuser:appops"}}}, "chmod '0750' '/opt/app/bin'"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateStep(tc.step); err != nil {
				t.Fatalf("validateStep(%s) failed: %v", tc.name, err)
			}
			spec, _, err := compileBuiltinStepToScript(tc.step)
			if err != nil {
				t.Fatalf("compileBuiltinStepToScript(%s) failed: %v", tc.name, err)
			}
			script := spec.string("script")
			if !strings.Contains(script, tc.wantInCmd) {
				t.Fatalf("compiled %s script missing %q:\n%s", tc.name, tc.wantInCmd, script)
			}
			if tc.name == "addUser" && strings.Contains(script, "secret-val") {
				t.Fatalf("addUser compiled script must never inline raw password:\n%s", script)
			}
		})
	}

	// C-class safety guards on built-in steps: block root deletion, system root deletion, traversal, bad mode.
	badCases := []document{
		{"stepName": "bad1", "stepType": "delUser", "userName": "root"},
		{"stepName": "bad2", "stepType": "delGroup", "groupName": "root"},
		{"stepName": "bad3", "stepType": "addUser", "userName": "bad;id", "password": "x"},
		{"stepName": "bad4", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/etc"}}},
		{"stepName": "bad5", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/"}}},
		{"stepName": "bad6", "stepType": "copyFile", "fileParams": []any{map[string]any{"srcPath": "/opt/../etc/passwd", "destPath": "/tmp/x"}}},
		{"stepName": "bad7", "stepType": "updatePermissions", "fileParams": []any{map[string]any{"filePath": "/opt/x", "mode": "9999"}}},
	}
	for _, bad := range badCases {
		if _, _, err := compileBuiltinStepToScript(bad); err == nil {
			t.Fatalf("expected unsafe step %v to be rejected", bad["stepName"])
		}
	}

	// A-09: sendAPI execMachine=remote compiles to controlled curl script & rejects non-http schemes.
	remoteOK := document{
		"stepName": "health-probe", "stepType": "sendAPI", "execMachine": "remote",
		"apiUrl": "http://127.0.0.1:8080/healthz", "apiType": "GET", "successCode": "200", "outParam": "probe", "apigSign": false,
	}
	if err := validateStep(remoteOK); err != nil {
		t.Fatalf("validateStep remote sendAPI failed: %v", err)
	}
	spec, _, err := compileRemoteSendAPIToScript(remoteOK)
	if err != nil {
		t.Fatalf("compileRemoteSendAPIToScript failed: %v", err)
	}
	if !strings.Contains(spec.string("script"), "curl -sS") || !strings.Contains(spec.string("script"), "http://127.0.0.1:8080/healthz") {
		t.Fatalf("unexpected remote sendAPI compiled script: %s", spec.string("script"))
	}
	remoteBad := document{
		"stepName": "bad-scheme", "stepType": "sendAPI", "execMachine": "remote",
		"apiUrl": "file:///etc/passwd", "apiType": "GET", "successCode": "200", "outParam": "probe", "apigSign": false,
	}
	if _, _, err := compileRemoteSendAPIToScript(remoteBad); err == nil {
		t.Fatal("expected non-http remote sendAPI URL to be rejected")
	}

	// A-15: createVPCHWC and createSubNetHWC registered in steps_rules.go.
	for _, k := range []string{"createVPCHWC", "createSubNetHWC"} {
		if err := validateStep(document{"stepName": k, "stepType": k}); err != nil {
			t.Fatalf("expected %s to pass validateStep, got %v", k, err)
		}
	}

	// A-03: decryptDeploymentSecret unwraps ENC(...) and decrypts AESGCM values.
	workKey := "0123456789abcdef"
	enc, err := legacyobject.EncryptValue("pg-secret-pass", []byte(workKey))
	if err != nil {
		t.Fatalf("EncryptValue failed: %v", err)
	}
	got, err := decryptDeploymentSecret("ENC("+enc+")", workKey)
	if err != nil || got != "pg-secret-pass" {
		t.Fatalf("decryptDeploymentSecret failed: got=%q err=%v", got, err)
	}
	if _, err := decryptDeploymentSecret(enc, ""); err == nil {
		t.Fatal("expected encrypted secret with empty workKey to fail closed")
	}
}
