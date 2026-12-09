package iam

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestPasswordHashingArgon2idAndLegacyCompat(t *testing.T) {
	const pass = "HiOPS-StrongPass!2026"
	h, err := hashAccountPassword(pass)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, argon2Prefix) {
		t.Fatalf("expected argon2id hash prefix, got %q", h)
	}
	if needsPasswordRehash(h) {
		t.Fatal("fresh argon2id hash must not request rehash")
	}
	if !matchesAccountPassword(h, pass) {
		t.Fatal("argon2id hash failed to match original password")
	}
	if matchesAccountPassword(h, pass+"x") {
		t.Fatal("argon2id hash matched wrong password")
	}

	// Legacy bcrypt compatibility + rehash detection
	bcryptHash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if !matchesAccountPassword(string(bcryptHash), pass) {
		t.Fatal("legacy bcrypt hash failed verification")
	}
	if matchesAccountPassword(string(bcryptHash), "wrong-password") {
		t.Fatal("legacy bcrypt hash matched wrong password")
	}
	if !needsPasswordRehash(string(bcryptHash)) {
		t.Fatal("legacy bcrypt hash must trigger rehash")
	}

	// Legacy PBKDF2-SHA256 compatibility + rehash detection
	salt := []byte("0123456789abcdef")
	key, err := pbkdf2.Key(sha256.New, pass, salt, 600000, 32)
	if err != nil {
		t.Fatal(err)
	}
	pbkdf2Hash := legacyPBKDF2Prefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
	if !matchesAccountPassword(pbkdf2Hash, pass) {
		t.Fatal("legacy pbkdf2 hash failed verification")
	}
	if !needsPasswordRehash(pbkdf2Hash) {
		t.Fatal("legacy pbkdf2 hash must trigger rehash")
	}
}

func TestValidPasswordPolicy(t *testing.T) {
	cases := []struct {
		pass string
		want bool
	}{
		{"Short1!a", false},                   // < 12 chars
		{"alllowercasepassword", false},       // 1 class
		{"lowercase-with-dash", false},        // 2 classes
		{"LowerUpperOnlyPass", false},         // 2 classes
		{"LowerUpper12", true},                // 12 chars, 3 classes
		{"lowercase-1234", true},              // 14 chars, 3 classes (lower, digit, symbol)
		{"StrongPass!2026", true},             // 4 classes
		{"            ", false},               // whitespace only
		{strings.Repeat("Aa1!", 33), false},   // > 128 chars
		{"中文安全密码Ab1234", true},               // Unicode + upper + lower + digit
	}
	for _, tc := range cases {
		if got := ValidPasswordPolicy(tc.pass); got != tc.want {
			t.Errorf("ValidPasswordPolicy(%q) = %v, want %v", tc.pass, got, tc.want)
		}
	}
}

func TestTOTPRFC6238AndRecoveryCodes(t *testing.T) {
	// RFC 6238 Appendix B SHA-1 test vector: secret "12345678901234567890", T=59 -> 94287082 (6 digits: 287082)
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	ts := time.Unix(59, 0).UTC()
	code, err := ComputeTOTPAt(secret, ts)
	if err != nil {
		t.Fatal(err)
	}
	if code != "287082" {
		t.Fatalf("RFC 6238 vector at t=59: got %s, want 287082", code)
	}
	if !VerifyTOTPAt(secret, code, ts) {
		t.Fatal("VerifyTOTPAt rejected exact time")
	}
	if !VerifyTOTPAt(secret, code, ts.Add(30*time.Second)) {
		t.Fatal("VerifyTOTPAt rejected +1 step skew")
	}
	if !VerifyTOTPAt(secret, code, ts.Add(-30*time.Second)) {
		t.Fatal("VerifyTOTPAt rejected -1 step skew")
	}
	if VerifyTOTPAt(secret, code, ts.Add(90*time.Second)) {
		t.Fatal("VerifyTOTPAt accepted code outside skew window")
	}

	uri := BuildOTPAuthURI("alice", secret)
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) {
		t.Fatalf("unexpected otpauth URI: %s", uri)
	}

	plain, hashes, err := generateRecoveryCodes()
	if err != nil || len(plain) != recoveryCodeCount || len(hashes) != recoveryCodeCount {
		t.Fatalf("unexpected recovery codes: len=%d/%d err=%v", len(plain), len(hashes), err)
	}
	if tokenDigest(normalizeRecoveryCode(plain[0])) != hashes[0] {
		t.Fatal("recovery code digest mismatch")
	}
}

func TestLDAPEscapingAndLoopbackAuth(t *testing.T) {
	if got := EscapeLDAPFilter(`a*(b)\c`); got != `a\2a\28b\29\5cc` {
		t.Fatalf("unexpected escaped LDAP filter: %q", got)
	}
	if got := EscapeLDAPDN(`cn=a,b+c`); got != `cn\=a\,b\+c` {
		t.Fatalf("unexpected escaped LDAP DN: %q", got)
	}

	// Start minimal loopback LDAPv3 test server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveMockLDAP(ln, map[string]mockLDAPUser{
		"ldap-alice": {
			DN:       "uid=ldap-alice,ou=people,dc=hiops,dc=local",
			Password: "LdapUserPass!2026",
			Name:     "LDAP 爱丽丝",
			Email:    "alice@hiops.local",
			Groups:   []string{"cn=sre-team,ou=groups,dc=hiops,dc=local"},
		},
	}, "cn=bind,dc=hiops,dc=local", "BindSecret!2026")

	cfg := LDAPConfig{
		URL:          "ldap://" + ln.Addr().String(),
		BindDN:       "cn=bind,dc=hiops,dc=local",
		BindPassword: "BindSecret!2026",
		BaseDN:       "ou=people,dc=hiops,dc=local",
		UserFilter:   "(uid=%s)",
		UsernameAttr: "uid",
		NameAttr:     "cn",
		EmailAttr:    "mail",
		GroupAttr:    "memberOf",
	}
	ident, err := AuthenticateLDAP(context.Background(), cfg, "ldap-alice", "LdapUserPass!2026")
	if err != nil {
		t.Fatalf("AuthenticateLDAP failed: %v", err)
	}
	if ident.Username != "ldap-alice" || ident.Name != "LDAP 爱丽丝" || ident.Email != "alice@hiops.local" || len(ident.Groups) != 1 {
		t.Fatalf("unexpected LDAP identity: %+v", ident)
	}
	if _, err := AuthenticateLDAP(context.Background(), cfg, "ldap-alice", "wrong-pass"); err == nil {
		t.Fatal("expected wrong LDAP password to fail")
	}
}

type mockLDAPUser struct {
	DN, Password, Name, Email string
	Groups                    []string
}

func serveMockLDAP(ln net.Listener, users map[string]mockLDAPUser, bindDN, bindPass string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			for {
				tag, val, err := berReadElement(c)
				if err != nil || tag != 0x30 {
					return
				}
				r := bytes.NewReader(val)
				_, msgIDBytes, err := berReadElement(r)
				if err != nil {
					return
				}
				msgID := 0
				for _, b := range msgIDBytes {
					msgID = (msgID << 8) | int(b)
				}
				opTag, opVal, err := berReadElement(r)
				if err != nil {
					return
				}
				switch opTag {
				case 0x60: // BindRequest
					br := bytes.NewReader(opVal)
					_, _, _ = berReadElement(br) // version
					_, dnBytes, _ := berReadElement(br)
					_, pwBytes, _ := berReadElement(br)
					dn, pw := string(dnBytes), string(pwBytes)
					code := 49 // invalidCredentials
					if dn == bindDN && pw == bindPass {
						code = 0
					} else {
						for _, u := range users {
							if u.DN == dn && u.Password == pw {
								code = 0
								break
							}
						}
					}
					var resp bytes.Buffer
					resp.Write(berEnum(code))
					resp.Write(berOctetString(""))
					resp.Write(berOctetString(""))
					var env bytes.Buffer
					env.Write(berInteger(msgID))
					env.Write(berWrap(0x61, resp.Bytes()))
					_, _ = c.Write(berWrap(0x30, env.Bytes()))
				case 0x63: // SearchRequest
					sr := bytes.NewReader(opVal)
					for i := 0; i < 6; i++ {
						_, _, _ = berReadElement(sr)
					}
					_, filterVal, _ := berReadElement(sr)
					fr := bytes.NewReader(filterVal)
					_, _, _ = berReadElement(fr) // attr
					_, targetVal, _ := berReadElement(fr)
					if u, ok := users[string(targetVal)]; ok {
						var attrs bytes.Buffer
						writeAttr := func(k string, vals ...string) {
							var set bytes.Buffer
							for _, v := range vals {
								set.Write(berOctetString(v))
							}
							var pa bytes.Buffer
							pa.Write(berOctetString(k))
							pa.Write(berWrap(0x31, set.Bytes()))
							attrs.Write(berWrap(0x30, pa.Bytes()))
						}
						writeAttr("uid", string(targetVal))
						writeAttr("cn", u.Name)
						writeAttr("mail", u.Email)
						if len(u.Groups) > 0 {
							writeAttr("memberOf", u.Groups...)
						}
						var entry bytes.Buffer
						entry.Write(berOctetString(u.DN))
						entry.Write(berWrap(0x30, attrs.Bytes()))
						var env bytes.Buffer
						env.Write(berInteger(msgID))
						env.Write(berWrap(0x64, entry.Bytes()))
						_, _ = c.Write(berWrap(0x30, env.Bytes()))
					}
					var done bytes.Buffer
					done.Write(berEnum(0))
					done.Write(berOctetString(""))
					done.Write(berOctetString(""))
					var doneEnv bytes.Buffer
					doneEnv.Write(berInteger(msgID))
					doneEnv.Write(berWrap(0x65, done.Bytes()))
					_, _ = c.Write(berWrap(0x30, doneEnv.Bytes()))
				}
			}
		}(conn)
	}
}
