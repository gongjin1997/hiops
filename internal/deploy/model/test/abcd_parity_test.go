package model_test

import (
	"strings"
	"testing"

	"hiops/internal/keyring"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/step"
)

func TestABCDAllTenBuiltinStepsAndRemoteSendAPICompileAndSecurityGuards(t *testing.T) {
	// A-01: All 10 built-in ScriptSteps (5) + FileSteps (5) compile into safe POSIX scripts.
	cases := []struct {
		name      string
		step      contract.Document
		wantInCmd string
	}{
		{"addGroup", contract.Document{"stepName": "g1", "stepType": "addGroup", "groupName": "appops", "gid": "2001"}, "groupadd -g '2001' 'appops'"},
		{"delGroup", contract.Document{"stepName": "g2", "stepType": "delGroup", "groupName": "appops"}, "groupdel 'appops'"},
		{"addUser", contract.Document{"stepName": "u1", "stepType": "addUser", "userName": "appuser", "password": "secret-val", "groupName": "appops"}, "chpasswd"},
		{"delUser", contract.Document{"stepName": "u2", "stepType": "delUser", "userName": "appuser"}, "userdel -r 'appuser'"},
		{"updateUser", contract.Document{"stepName": "u3", "stepType": "updateUser", "userName": "appuser", "password": "new-pass", "groupName": "appops"}, "usermod -g 'appops' 'appuser'"},
		{"copyFile", contract.Document{"stepName": "f1", "stepType": "copyFile", "fileParams": []any{map[string]any{"srcPath": "/opt/a.conf", "destPath": "/opt/b.conf"}}}, "cp -af '/opt/a.conf' '/opt/b.conf'"},
		{"deleteFile", contract.Document{"stepName": "f2", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/tmp/app-cache/old.tmp"}}}, "rm -rf -- '/tmp/app-cache/old.tmp'"},
		{"sedProfile", contract.Document{"stepName": "f3", "stepType": "sedProfile", "fileParams": []any{map[string]any{"filePath": "/opt/app/app.env", "oldStr": "DEBUG=true", "newStr": "DEBUG=false"}}}, "DEBUG=false"},
		{"uncompress", contract.Document{"stepName": "f4", "stepType": "uncompress", "fileParams": []any{map[string]any{"filePath": "/opt/pkg.tar.gz", "destPath": "/opt/release"}}}, "unsafe tar path"},
		{"updatePermissions", contract.Document{"stepName": "f5", "stepType": "updatePermissions", "fileParams": []any{map[string]any{"filePath": "/opt/app/bin", "mode": "0750", "owner": "appuser:appops"}}}, "chmod '0750' '/opt/app/bin'"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := model.ValidateStep(tc.step); err != nil {
				t.Fatalf("validateStep(%s) failed: %v", tc.name, err)
			}
			spec, _, err := step.CompileBuiltinStepToScript(tc.step)
			if err != nil {
				t.Fatalf("compileBuiltinStepToScript(%s) failed: %v", tc.name, err)
			}
			script := spec.String("script")
			if !strings.Contains(script, tc.wantInCmd) {
				t.Fatalf("compiled %s script missing %q:\n%s", tc.name, tc.wantInCmd, script)
			}
			if tc.name == "addUser" && strings.Contains(script, "secret-val") {
				t.Fatalf("addUser compiled script must never inline raw password:\n%s", script)
			}
		})
	}

	// C-class safety guards on built-in steps: block root deletion, system root deletion, traversal, bad mode.
	badCases := []contract.Document{
		{"stepName": "bad1", "stepType": "delUser", "userName": "root"},
		{"stepName": "bad2", "stepType": "delGroup", "groupName": "root"},
		{"stepName": "bad3", "stepType": "addUser", "userName": "bad;id", "password": "x"},
		{"stepName": "bad4", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/etc"}}},
		{"stepName": "bad5", "stepType": "deleteFile", "fileParams": []any{map[string]any{"filePath": "/"}}},
		{"stepName": "bad6", "stepType": "copyFile", "fileParams": []any{map[string]any{"srcPath": "/opt/../etc/passwd", "destPath": "/tmp/x"}}},
		{"stepName": "bad7", "stepType": "updatePermissions", "fileParams": []any{map[string]any{"filePath": "/opt/x", "mode": "9999"}}},
	}
	for _, bad := range badCases {
		if _, _, err := step.CompileBuiltinStepToScript(bad); err == nil {
			t.Fatalf("expected unsafe step %v to be rejected", bad["stepName"])
		}
	}

	// A-09: sendAPI execMachine=remote compiles to controlled curl script & rejects non-http schemes.
	remoteOK := contract.Document{
		"stepName": "health-probe", "stepType": "sendAPI", "execMachine": "remote",
		"apiUrl": "http://127.0.0.1:8080/healthz", "apiType": "GET", "successCode": "200", "outParam": "probe",
	}
	if err := model.ValidateStep(remoteOK); err != nil {
		t.Fatalf("validateStep remote sendAPI failed: %v", err)
	}
	spec, _, err := step.CompileRemoteSendAPIToScript(remoteOK)
	if err != nil {
		t.Fatalf("compileRemoteSendAPIToScript failed: %v", err)
	}
	if !strings.Contains(spec.String("script"), "curl -sS") || !strings.Contains(spec.String("script"), "http://127.0.0.1:8080/healthz") {
		t.Fatalf("unexpected remote sendAPI compiled script: %s", spec.String("script"))
	}
	remoteBad := contract.Document{
		"stepName": "bad-scheme", "stepType": "sendAPI", "execMachine": "remote",
		"apiUrl": "file:///etc/passwd", "apiType": "GET", "successCode": "200", "outParam": "probe",
	}
	if _, _, err := step.CompileRemoteSendAPIToScript(remoteBad); err == nil {
		t.Fatal("expected non-http remote sendAPI URL to be rejected")
	}

	// A-03: decryptDeploymentSecret unwraps ENC(...) and decrypts AESGCM values.
	workKey := "0123456789abcdef"
	enc, err := keyring.EncryptValue("pg-secret-pass", []byte(workKey))
	if err != nil {
		t.Fatalf("EncryptValue failed: %v", err)
	}
	got, err := contract.DecryptDeploymentSecret("ENC("+enc+")", workKey)
	if err != nil || got != "pg-secret-pass" {
		t.Fatalf("decryptDeploymentSecret failed: got=%q err=%v", got, err)
	}
	if _, err := contract.DecryptDeploymentSecret(enc, ""); err == nil {
		t.Fatal("expected encrypted secret with empty workKey to fail closed")
	}
}
