package iam

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LDAPConfig holds connection and directory search settings for optional LDAP SSO (方案 7.2).
type LDAPConfig struct {
	URL            string
	BindDN         string
	BindPassword   string
	BaseDN         string
	UserFilter     string // e.g. "(uid=%s)"
	UserDNTemplate string // optional direct bind template, e.g. "uid=%s,ou=users,dc=example,dc=com"
	UsernameAttr   string // default "uid"
	NameAttr       string // default "cn"
	EmailAttr      string // default "mail"
	GroupAttr      string // default "memberOf"
	InsecureTLS    bool
}

// EscapeLDAPFilter escapes user input per RFC 4515 §3 to prevent LDAP filter injection.
func EscapeLDAPFilter(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\5c`)
		case '*':
			b.WriteString(`\2a`)
		case '(':
			b.WriteString(`\28`)
		case ')':
			b.WriteString(`\29`)
		case 0:
			b.WriteString(`\00`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// EscapeLDAPDN escapes special DN characters per RFC 4514 §2.4.
func EscapeLDAPDN(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ',', '+', '"', '\\', '<', '>', ';', '=':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// AuthenticateLDAP performs RFC 4511 LDAPv3 bind + optional search + user credential bind.
func AuthenticateLDAP(ctx context.Context, cfg LDAPConfig, username, password string) (ssoIdentity, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return ssoIdentity{}, errors.New("账号或密码不能为空")
	}
	conn, err := dialLDAP(ctx, cfg.URL, cfg.InsecureTLS)
	if err != nil {
		return ssoIdentity{}, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	}

	msgID := 1
	userDN := ""
	attrs := map[string][]string{}

	if cfg.UserDNTemplate != "" && cfg.BindDN == "" {
		userDN = fmt.Sprintf(cfg.UserDNTemplate, EscapeLDAPDN(username))
	} else {
		// Service bind (anonymous if BindDN == "") followed by user search.
		if err := ldapSimpleBind(conn, msgID, cfg.BindDN, cfg.BindPassword); err != nil {
			return ssoIdentity{}, fmt.Errorf("ldap service bind: %w", err)
		}
		msgID++
		filterAttr := cfg.UsernameAttr
		if filterAttr == "" {
			filterAttr = "uid"
		}
		filterVal := EscapeLDAPFilter(username)
		if cfg.UserFilter != "" {
			// Parse simple equality filter "(attr=%s)" for BER encoding.
			if a := extractEqualityAttr(cfg.UserFilter); a != "" {
				filterAttr = a
			}
		}
		dn, foundAttrs, err := ldapSearchEquality(conn, msgID, cfg.BaseDN, filterAttr, filterVal)
		if err != nil {
			return ssoIdentity{}, err
		}
		msgID++
		userDN = dn
		attrs = foundAttrs
	}

	// Authenticate the end-user by binding as their resolved DN with submitted password.
	if err := ldapSimpleBind(conn, msgID, userDN, password); err != nil {
		return ssoIdentity{}, &releaseError{Status: http.StatusUnauthorized, Message: "LDAP 账号或密码有误"}
	}

	firstAttr := func(name, fallback string) string {
		if name == "" {
			return fallback
		}
		for k, vals := range attrs {
			if strings.EqualFold(k, name) && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
				return strings.TrimSpace(vals[0])
			}
		}
		return fallback
	}
	allAttr := func(name string) []string {
		if name == "" {
			return nil
		}
		for k, vals := range attrs {
			if strings.EqualFold(k, name) {
				return vals
			}
		}
		return nil
	}

	uAttr := cfg.UsernameAttr
	if uAttr == "" {
		uAttr = "uid"
	}
	nAttr := cfg.NameAttr
	if nAttr == "" {
		nAttr = "cn"
	}
	eAttr := cfg.EmailAttr
	if eAttr == "" {
		eAttr = "mail"
	}
	gAttr := cfg.GroupAttr
	if gAttr == "" {
		gAttr = "memberOf"
	}
	resolvedUser := firstAttr(uAttr, username)
	return ssoIdentity{
		Subject:  userDN,
		Username: resolvedUser,
		Name:     firstAttr(nAttr, resolvedUser),
		Email:    firstAttr(eAttr, ""),
		Groups:   allAttr(gAttr),
	}, nil
}

func extractEqualityAttr(filter string) string {
	s := strings.TrimSpace(filter)
	s = strings.TrimPrefix(s, "(")
	s = strings.TrimSuffix(s, ")")
	if attr, _, ok := strings.Cut(s, "="); ok {
		return strings.TrimSpace(attr)
	}
	return ""
}

func dialLDAP(ctx context.Context, rawURL string, insecureTLS bool) (net.Conn, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return nil, errors.New("LDAP 地址无效")
	}
	host := u.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		if u.Scheme == "ldaps" {
			host = net.JoinHostPort(host, "636")
		} else {
			host = net.JoinHostPort(host, "389")
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if u.Scheme == "ldaps" {
		serverName, _, _ := net.SplitHostPort(host)
		return (&tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: serverName, InsecureSkipVerify: insecureTLS, MinVersion: tls.VersionTLS12},
		}).DialContext(ctx, "tcp", host)
	}
	return dialer.DialContext(ctx, "tcp", host)
}

// --- Minimal RFC 4511 BER encoding / decoding ---

func berEncodeLength(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(n))
	i := 0
	for i < 3 && buf[i] == 0 {
		i++
	}
	out := make([]byte, 0, 1+(4-i))
	out = append(out, byte(0x80|(4-i)))
	out = append(out, buf[i:]...)
	return out
}

func berWrap(tag byte, content []byte) []byte {
	length := berEncodeLength(len(content))
	out := make([]byte, 0, 1+len(length)+len(content))
	out = append(out, tag)
	out = append(out, length...)
	out = append(out, content...)
	return out
}

func berInteger(v int) []byte {
	if v == 0 {
		return berWrap(0x02, []byte{0})
	}
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(v))
	i := 0
	for i < 3 && buf[i] == 0 {
		i++
	}
	if buf[i]&0x80 != 0 {
		return berWrap(0x02, append([]byte{0}, buf[i:]...))
	}
	return berWrap(0x02, buf[i:])
}

func berOctetString(s string) []byte { return berWrap(0x04, []byte(s)) }
func berBool(b bool) []byte {
	if b {
		return berWrap(0x01, []byte{0xff})
	}
	return berWrap(0x01, []byte{0x00})
}
func berEnum(v int) []byte { return berWrap(0x0a, []byte{byte(v)}) }

func berReadElement(r io.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	tag := hdr[0]
	var length int
	if hdr[1]&0x80 == 0 {
		length = int(hdr[1])
	} else {
		nBytes := int(hdr[1] & 0x7f)
		if nBytes == 0 || nBytes > 4 {
			return 0, nil, errors.New("invalid BER length")
		}
		lenBuf := make([]byte, nBytes)
		if _, err := io.ReadFull(r, lenBuf); err != nil {
			return 0, nil, err
		}
		for _, b := range lenBuf {
			length = (length << 8) | int(b)
		}
	}
	if length > 4<<20 {
		return 0, nil, errors.New("BER element exceeds limit")
	}
	val := make([]byte, length)
	if _, err := io.ReadFull(r, val); err != nil {
		return 0, nil, err
	}
	return tag, val, nil
}

func ldapSimpleBind(conn net.Conn, msgID int, dn, password string) error {
	var body bytes.Buffer
	body.Write(berInteger(3))                // LDAPv3
	body.Write(berOctetString(dn))           // name
	body.Write(berWrap(0x80, []byte(password))) // simple auth choice [0]
	bindReq := berWrap(0x60, body.Bytes())   // BindRequest [APPLICATION 0]
	var msg bytes.Buffer
	msg.Write(berInteger(msgID))
	msg.Write(bindReq)
	if _, err := conn.Write(berWrap(0x30, msg.Bytes())); err != nil {
		return err
	}
	tag, val, err := berReadElement(conn)
	if err != nil {
		return err
	}
	if tag != 0x30 {
		return errors.New("unexpected LDAP response envelope")
	}
	r := bytes.NewReader(val)
	if _, _, err := berReadElement(r); err != nil { // messageID
		return err
	}
	opTag, opVal, err := berReadElement(r)
	if err != nil || opTag != 0x61 { // BindResponse [APPLICATION 1]
		return errors.New("expected LDAP BindResponse")
	}
	opR := bytes.NewReader(opVal)
	resTag, resVal, err := berReadElement(opR)
	if err != nil || resTag != 0x0a || len(resVal) == 0 {
		return errors.New("malformed LDAP BindResponse resultCode")
	}
	if resVal[0] != 0 {
		return fmt.Errorf("ldap bind failed with result code %d", resVal[0])
	}
	return nil
}

func ldapSearchEquality(conn net.Conn, msgID int, baseDN, attr, value string) (string, map[string][]string, error) {
	var eq bytes.Buffer
	eq.Write(berOctetString(attr))
	eq.Write(berOctetString(value))
	filter := berWrap(0xa3, eq.Bytes()) // equalityMatch [3]

	var body bytes.Buffer
	body.Write(berOctetString(baseDN))
	body.Write(berEnum(2))   // wholeSubtree
	body.Write(berEnum(0))   // neverDerefAliases
	body.Write(berInteger(5)) // sizeLimit
	body.Write(berInteger(5)) // timeLimit
	body.Write(berBool(false))
	body.Write(filter)
	body.Write(berWrap(0x30, nil)) // all attributes

	var msg bytes.Buffer
	msg.Write(berInteger(msgID))
	msg.Write(berWrap(0x63, body.Bytes())) // SearchRequest [APPLICATION 3]
	if _, err := conn.Write(berWrap(0x30, msg.Bytes())); err != nil {
		return "", nil, err
	}

	var foundDN string
	foundAttrs := map[string][]string{}
	for {
		tag, val, err := berReadElement(conn)
		if err != nil {
			return "", nil, err
		}
		if tag != 0x30 {
			return "", nil, errors.New("unexpected LDAP search envelope")
		}
		r := bytes.NewReader(val)
		if _, _, err := berReadElement(r); err != nil { // msgID
			return "", nil, err
		}
		opTag, opVal, err := berReadElement(r)
		if err != nil {
			return "", nil, err
		}
		switch opTag {
		case 0x64: // SearchResultEntry [APPLICATION 4]
			er := bytes.NewReader(opVal)
			_, dnBytes, err := berReadElement(er)
			if err != nil {
				return "", nil, err
			}
			if foundDN == "" {
				foundDN = string(dnBytes)
				_, attrListBytes, err := berReadElement(er)
				if err == nil {
					ar := bytes.NewReader(attrListBytes)
					for ar.Len() > 0 {
						_, partialBytes, err := berReadElement(ar)
						if err != nil {
							break
						}
						pr := bytes.NewReader(partialBytes)
						_, typeBytes, err := berReadElement(pr)
						if err != nil {
							continue
						}
						_, valsSetBytes, err := berReadElement(pr)
						if err != nil {
							continue
						}
						vr := bytes.NewReader(valsSetBytes)
						var vals []string
						for vr.Len() > 0 {
							_, vBytes, err := berReadElement(vr)
							if err != nil {
								break
							}
							vals = append(vals, string(vBytes))
						}
						foundAttrs[string(typeBytes)] = vals
					}
				}
			}
		case 0x65: // SearchResultDone [APPLICATION 5]
			dr := bytes.NewReader(opVal)
			_, codeBytes, err := berReadElement(dr)
			if err != nil || len(codeBytes) == 0 || codeBytes[0] != 0 {
				return "", nil, errors.New("LDAP 查询失败")
			}
			if foundDN == "" {
				return "", nil, &releaseError{Status: http.StatusUnauthorized, Message: "LDAP 账号或密码有误"}
			}
			return foundDN, foundAttrs, nil
		default:
			// Ignore SearchResultReference (0x73) or intermediate responses.
		}
	}
}

func (s *Service) handleLDAPLogin(w http.ResponseWriter, r *http.Request) {
	if !s.allowPasswordAttempt(r) {
		fail(w, http.StatusTooManyRequests, "登录次数过多，请稍后再试")
		return
	}
	rec, err := s.loadSSOProvider(r.Context(), "ldap")
	if err != nil {
		internalError(w, err)
		return
	}
	if rec == nil || !rec.Enabled {
		fail(w, http.StatusNotFound, "LDAP 单点登录未启用")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	insecureTLS, _ := rec.Config["insecureTls"].(bool)
	cfg := LDAPConfig{
		URL:            cfgString(rec.Config, "url", ""),
		BindDN:         cfgString(rec.Config, "bindDn", ""),
		BindPassword:   rec.Secret,
		BaseDN:         cfgString(rec.Config, "baseDn", ""),
		UserFilter:     cfgString(rec.Config, "userFilter", "(uid=%s)"),
		UserDNTemplate: cfgString(rec.Config, "userDnTemplate", ""),
		UsernameAttr:   cfgString(rec.Config, "usernameAttr", "uid"),
		NameAttr:       cfgString(rec.Config, "nameAttr", "cn"),
		EmailAttr:      cfgString(rec.Config, "emailAttr", "mail"),
		GroupAttr:      cfgString(rec.Config, "groupAttr", "memberOf"),
		InsecureTLS:    insecureTLS,
	}
	ext, err := AuthenticateLDAP(r.Context(), cfg, in.Username, in.Password)
	if err != nil {
		var re *releaseError
		if errors.As(err, &re) {
			changeHTTP(w, err)
			return
		}
		fail(w, http.StatusBadGateway, "LDAP 认证服务不可用: "+err.Error())
		return
	}
	actor, err := s.completeSSOLogin(w, r, rec, ext)
	if err != nil {
		changeHTTP(w, err)
		return
	}
	writeJSON(w, http.StatusOK, actor)
}
