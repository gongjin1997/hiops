package iam_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"hiops/internal/iam/ldap"
	"hiops/internal/iam/password"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/totp"
	"hiops/internal/store"
)

func TestPasswordHashingArgon2idAndLegacyCompat(t *testing.T) {
	const pass = "HiOPS-StrongPass!2026"
	h, err := password.Hash(pass)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, password.Argon2Prefix) {
		t.Fatalf("expected argon2id hash prefix, got %q", h)
	}
	if password.NeedsRehash(h) {
		t.Fatal("fresh argon2id hash must not request rehash")
	}
	if !password.Matches(h, pass) {
		t.Fatal("argon2id hash failed to match original password")
	}
	if password.Matches(h, pass+"x") {
		t.Fatal("argon2id hash matched wrong password")
	}

	// Legacy bcrypt compatibility + rehash detection
	bcryptHash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if !password.Matches(string(bcryptHash), pass) {
		t.Fatal("legacy bcrypt hash failed verification")
	}
	if password.Matches(string(bcryptHash), "wrong-password") {
		t.Fatal("legacy bcrypt hash matched wrong password")
	}
	if !password.NeedsRehash(string(bcryptHash)) {
		t.Fatal("legacy bcrypt hash must trigger rehash")
	}

	// Legacy PBKDF2-SHA256 compatibility + rehash detection
	salt := []byte("0123456789abcdef")
	key, err := pbkdf2.Key(sha256.New, pass, salt, 600000, 32)
	if err != nil {
		t.Fatal(err)
	}
	pbkdf2Hash := password.LegacyPBKDF2Prefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
	if !password.Matches(pbkdf2Hash, pass) {
		t.Fatal("legacy pbkdf2 hash failed verification")
	}
	if !password.NeedsRehash(pbkdf2Hash) {
		t.Fatal("legacy pbkdf2 hash must trigger rehash")
	}
}

func TestValidPasswordPolicy(t *testing.T) {
	cases := []struct {
		pass string
		want bool
	}{
		{"Short1!a", false},                 // < 12 chars
		{"alllowercasepassword", false},     // 1 class
		{"lowercase-with-dash", false},      // 2 classes
		{"LowerUpperOnlyPass", false},       // 2 classes
		{"LowerUpper12", true},              // 12 chars, 3 classes
		{"lowercase-1234", true},            // 14 chars, 3 classes (lower, digit, symbol)
		{"StrongPass!2026", true},           // 4 classes
		{"            ", false},             // whitespace only
		{strings.Repeat("Aa1!", 33), false}, // > 128 chars
		{"中文安全密码Ab1234", true},              // Unicode + upper + lower + digit
	}
	for _, tc := range cases {
		if got := password.ValidPolicy(tc.pass); got != tc.want {
			t.Errorf("ValidPasswordPolicy(%q) = %v, want %v", tc.pass, got, tc.want)
		}
	}
}

func TestTOTPRFC6238AndRecoveryCodes(t *testing.T) {
	// RFC 6238 Appendix B SHA-1 test vector: secret "12345678901234567890", T=59 -> 94287082 (6 digits: 287082)
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	ts := time.Unix(59, 0).UTC()
	code, err := totp.ComputeTOTPAt(secret, ts)
	if err != nil {
		t.Fatal(err)
	}
	if code != "287082" {
		t.Fatalf("RFC 6238 vector at t=59: got %s, want 287082", code)
	}
	if !totp.VerifyTOTPAtForTest(secret, code, ts) {
		t.Fatal("VerifyTOTPAt rejected exact time")
	}
	if !totp.VerifyTOTPAtForTest(secret, code, ts.Add(30*time.Second)) {
		t.Fatal("VerifyTOTPAt rejected +1 step skew")
	}
	if !totp.VerifyTOTPAtForTest(secret, code, ts.Add(-30*time.Second)) {
		t.Fatal("VerifyTOTPAt rejected -1 step skew")
	}
	if totp.VerifyTOTPAtForTest(secret, code, ts.Add(90*time.Second)) {
		t.Fatal("VerifyTOTPAt accepted code outside skew window")
	}

	uri := totp.BuildOTPAuthURI("alice", secret)
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) {
		t.Fatalf("unexpected otpauth URI: %s", uri)
	}

	plain, hashes, err := totp.GenerateRecoveryCodesForTest()
	if err != nil || len(plain) != totp.RecoveryCodeCount || len(hashes) != totp.RecoveryCodeCount {
		t.Fatalf("unexpected recovery codes: len=%d/%d err=%v", len(plain), len(hashes), err)
	}
	if store.TokenDigest(totp.NormalizeRecoveryCodeForTest(plain[0])) != hashes[0] {
		t.Fatal("recovery code digest mismatch")
	}
}

func TestLDAPLoopbackAuth(t *testing.T) {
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

	cfg := ldap.LDAPConfig{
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
	ident, err := ldap.AuthenticateLDAP(context.Background(), cfg, "ldap-alice", "LdapUserPass!2026")
	if err != nil {
		t.Fatalf("AuthenticateLDAP failed: %v", err)
	}
	if ident.Username != "ldap-alice" || ident.Name != "LDAP 爱丽丝" || ident.Email != "alice@hiops.local" || len(ident.Groups) != 1 {
		t.Fatalf("unexpected LDAP identity: %+v", ident)
	}
	if _, err := ldap.AuthenticateLDAP(context.Background(), cfg, "ldap-alice", "wrong-pass"); err == nil {
		t.Fatal("expected wrong LDAP password to fail")
	}
}

// With a DN template the account name goes straight into the bind, escaped so
// that it cannot add parts to the DN.
func TestLDAPDirectBindTemplate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveMockLDAP(ln, map[string]mockLDAPUser{
		"alice":   {DN: "uid=alice,ou=people,dc=hiops,dc=local", Password: "DirectPass!2026"},
		"a,b+c=d": {DN: `uid=a\,b\+c\=d,ou=people,dc=hiops,dc=local`, Password: "EscapedPass!2026"},
	}, "", "")
	cfg := ldap.LDAPConfig{URL: "ldap://" + ln.Addr().String(), UserDNTemplate: "uid=%s,ou=people,dc=hiops,dc=local"}
	for name, pass := range map[string]string{"alice": "DirectPass!2026", "a,b+c=d": "EscapedPass!2026"} {
		if ident, err := ldap.AuthenticateLDAP(t.Context(), cfg, name, pass); err != nil || ident.Username != name || ident.Name != name {
			t.Fatalf("%s: %+v %v", name, ident, err)
		}
	}
	for name, pass := range map[string]string{"alice": "EscapedPass!2026", "alice,ou=people,dc=hiops,dc=local": "DirectPass!2026"} {
		if _, err := ldap.AuthenticateLDAP(t.Context(), cfg, name, pass); err == nil {
			t.Fatalf("%s logged in", name)
		}
	}
}

func TestLDAPCompoundFilterSpecialCharsAndValidation(t *testing.T) {
	// 1. ValidateLDAPUserFilter accepts simple & compound filters and rejects malformed ones.
	for _, valid := range []string{
		"(uid=%s)",
		"(&(objectClass=person)(memberOf=cn=sre-team,ou=groups,dc=hiops,dc=local)(uid=%s))",
		"(&(objectClass=*)(|(uid=%s)(mail=%s))(!(accountDisabled=true)))",
	} {
		if err := ldap.ValidateLDAPUserFilter(valid); err != nil {
			t.Fatalf("expected valid filter %q, got err=%v", valid, err)
		}
	}
	for _, invalid := range []string{
		"",
		"uid=%s",
		"(&(objectClass=person)(uid=%s)",
		"(&(objectClass=person)(uid=static))",
		"(&(uid=%d))",
		"(()(uid=%s))",
		"(! (uid=%s)(cn=a))",
	} {
		if err := ldap.ValidateLDAPUserFilter(invalid); err == nil {
			t.Fatalf("expected invalid filter %q to be rejected", invalid)
		}
	}

	// 2. Real loopback LDAP server evaluating BER compound AND/OR/NOT/Equality/Present filters!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	specialUser := `ops*(a)\b`
	go serveMockLDAP(ln, map[string]mockLDAPUser{
		"ldap-alice": {
			DN:          "uid=ldap-alice,ou=people,dc=hiops,dc=local",
			Password:    "LdapUserPass!2026",
			Name:        "LDAP 爱丽丝",
			Email:       "alice@hiops.local",
			ObjectClass: []string{"person", "inetOrgPerson"},
			Groups:      []string{"cn=sre-team,ou=groups,dc=hiops,dc=local"},
		},
		"ldap-outsider": {
			DN:          "uid=ldap-outsider,ou=people,dc=hiops,dc=local",
			Password:    "OutsiderPass!2026",
			Name:        "LDAP 外部用户",
			Email:       "outsider@hiops.local",
			ObjectClass: []string{"person"},
			Groups:      []string{"cn=guests,ou=groups,dc=hiops,dc=local"},
		},
		specialUser: {
			DN:          `uid=ops*\(a\)\\b,ou=people,dc=hiops,dc=local`,
			Password:    "SpecialUserPass!2026",
			Name:        "特殊字符用户",
			Email:       "special@hiops.local",
			ObjectClass: []string{"person"},
			Groups:      []string{"cn=sre-team,ou=groups,dc=hiops,dc=local"},
		},
	}, "cn=bind,dc=hiops,dc=local", "BindSecret!2026")

	cfg := ldap.LDAPConfig{
		URL:          "ldap://" + ln.Addr().String(),
		BindDN:       "cn=bind,dc=hiops,dc=local",
		BindPassword: "BindSecret!2026",
		BaseDN:       "ou=people,dc=hiops,dc=local",
		UserFilter:   "(&(objectClass=person)(memberOf=cn=sre-team,ou=groups,dc=hiops,dc=local)(uid=%s))",
		UsernameAttr: "uid",
		NameAttr:     "cn",
		EmailAttr:    "mail",
		GroupAttr:    "memberOf",
	}

	// Member matching compound filter succeeds.
	ident, err := ldap.AuthenticateLDAP(context.Background(), cfg, "ldap-alice", "LdapUserPass!2026")
	if err != nil || ident.Username != "ldap-alice" {
		t.Fatalf("expected compound filter match for ldap-alice, got ident=%+v err=%v", ident, err)
	}
	// Non-member rejected by compound group filter!
	if _, err := ldap.AuthenticateLDAP(context.Background(), cfg, "ldap-outsider", "OutsiderPass!2026"); err == nil {
		t.Fatal("expected ldap-outsider to be excluded by compound memberOf filter")
	}
	// Username containing '*', '(', ')', '\' MUST authenticate cleanly via raw BER equality bytes!
	specIdent, err := ldap.AuthenticateLDAP(context.Background(), cfg, specialUser, "SpecialUserPass!2026")
	if err != nil || specIdent.Username != specialUser {
		t.Fatalf("expected special-char username %q to authenticate via LDAP, got ident=%+v err=%v", specialUser, specIdent, err)
	}
	// Filter injection payload must NOT match ldap-alice!
	if _, err := ldap.AuthenticateLDAP(context.Background(), cfg, "*)(uid=ldap-alice", "LdapUserPass!2026"); err == nil {
		t.Fatal("expected LDAP filter injection payload to be rejected")
	}
}

func TestOIDCVerifyPinnedAlgorithmRejectsAlgConfusion(t *testing.T) {
	const secret = "oidc-shared-client-secret"
	claimsBytes, _ := json.Marshal(map[string]any{
		"iss":   "https://idp.example.invalid",
		"aud":   "hiops-client",
		"sub":   "attacker",
		"nonce": "n1",
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
	})
	makeJWT := func(alg string, signWithSecret bool) string {
		hdrBytes, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT"})
		input := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimsBytes)
		var sig []byte
		if signWithSecret {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(input))
			sig = mac.Sum(nil)
		}
		return input + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	// HS256 token signed with client_secret MUST be rejected when provider pins RS256!
	hsToken := makeJWT("HS256", true)
	if _, err := sso.VerifyOIDCIDTokenForTest(context.Background(), nil, hsToken, "https://idp.example.invalid", "hiops-client", "n1", "https://idp.example.invalid/jwks", secret, "RS256"); err == nil {
		t.Fatal("expected HS256 token to be rejected when OIDC provider pins RS256")
	}
	// alg=none MUST be rejected!
	noneToken := makeJWT("none", false)
	if _, err := sso.VerifyOIDCIDTokenForTest(context.Background(), nil, noneToken, "https://idp.example.invalid", "hiops-client", "n1", "", secret, "HS256"); err == nil {
		t.Fatal("expected alg=none token to be rejected")
	}
	// HS256 succeeds ONLY when provider explicitly pins HS256!
	claims, err := sso.VerifyOIDCIDTokenForTest(context.Background(), nil, hsToken, "https://idp.example.invalid", "hiops-client", "n1", "", secret, "HS256")
	if err != nil || claims["sub"] != "attacker" {
		t.Fatalf("expected HS256 token to pass when pinned to HS256, got claims=%v err=%v", claims, err)
	}
}

var (
	berReadElement = ldap.BERReadElementForTest
	berEnum        = ldap.BEREnumForTest
	berOctetString = ldap.BEROctetStringForTest
	berInteger     = ldap.BERIntegerForTest
	berWrap        = ldap.BERWrapForTest
)

type mockLDAPUser struct {
	DN, Password, Name, Email string
	ObjectClass               []string
	Groups                    []string
}

func evalMockLDAPFilter(tag byte, val []byte, uid string, u mockLDAPUser) bool {
	attrs := map[string][]string{
		"uid":         {uid},
		"cn":          {u.Name},
		"mail":        {u.Email},
		"memberof":    u.Groups,
		"objectclass": u.ObjectClass,
	}
	switch tag {
	case 0xa0: // AND
		r := bytes.NewReader(val)
		anyChild := false
		for r.Len() > 0 {
			ct, cv, err := berReadElement(r)
			if err != nil {
				return false
			}
			anyChild = true
			if !evalMockLDAPFilter(ct, cv, uid, u) {
				return false
			}
		}
		return anyChild
	case 0xa1: // OR
		r := bytes.NewReader(val)
		for r.Len() > 0 {
			ct, cv, err := berReadElement(r)
			if err != nil {
				return false
			}
			if evalMockLDAPFilter(ct, cv, uid, u) {
				return true
			}
		}
		return false
	case 0xa2: // NOT
		r := bytes.NewReader(val)
		ct, cv, err := berReadElement(r)
		if err != nil {
			return false
		}
		return !evalMockLDAPFilter(ct, cv, uid, u)
	case 0x87: // present
		vals := attrs[strings.ToLower(string(val))]
		return len(vals) > 0 && vals[0] != ""
	case 0xa3: // equalityMatch
		fr := bytes.NewReader(val)
		_, attrB, err1 := berReadElement(fr)
		_, valB, err2 := berReadElement(fr)
		if err1 != nil || err2 != nil {
			return false
		}
		for _, candidate := range attrs[strings.ToLower(string(attrB))] {
			if candidate == string(valB) {
				return true
			}
		}
		return false
	default:
		return false
	}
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
					filterTag, filterVal, _ := berReadElement(sr)
					for uidKey, u := range users {
						if !evalMockLDAPFilter(filterTag, filterVal, uidKey, u) {
							continue
						}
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
						writeAttr("uid", uidKey)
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
