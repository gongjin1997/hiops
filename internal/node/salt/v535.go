package salt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"

	"hiops/internal/keyring"
	"strings"
)

var saltHashArgPattern = regexp.MustCompile(`^(?:(?:sha256|sha512|md5):)?[a-fA-F0-9]{32,128}$`)

// ValidSaltHashArg validates the 1.9.13.535 file.check_hash hash argument.
func ValidSaltHashArg(v string) bool {
	return saltHashArgPattern.MatchString(strings.TrimSpace(v))
}

// ValidSaltManagedPath checks that a path is confined beneath /opt/hiops/files/.
func ValidSaltManagedPath(pathname string) bool {
	return validSaltFilePath(pathname, saltFileRoot+"/")
}

// CheckMinionStatus implements 1.9.13.535 SaltCheckService status classification
// ("ok", "timeout", "registered", "rejected", "denied", "unregistered") against
// a registered Salt 3008.6 master. It prefers read-only wheel key.list_all +
// local test.ping, and falls back gracefully to test.ping when wheel is restricted.
func (s *SaltBackend) CheckMinionStatus(ctx context.Context, target SaltTarget) (string, error) {
	if !exactSaltMinion.MatchString(target.Minion) {
		return "unregistered", ErrSaltUpstream
	}
	return s.minionStatus(ctx, target, false)
}

// Inspectable checks the exact registered selector and HTTPS policy, including
// for a candidate query which does not fetch encrypted credentials.
func (t SaltTarget) Inspectable() bool { return t.Name != "" && t.IP != "" && validSaltFileTarget(t) }

// InspectMinion uses only the current master registration. Canonical and
// legacy registrations bind credentials to different owners. Never try a
// second owner on failure or persist a converted envelope.
func (s *SaltBackend) InspectMinion(ctx context.Context, t *SaltTarget, v1 bool) (string, error) {
	if !t.Inspectable() {
		return "", ErrSaltUpstream
	}
	if v1 {
		pass, err := keyring.OpenCredential(s.key, "salt-master/"+s.environment+"/"+t.Master.ip, t.Master.credential)
		if err != nil || pass == "" {
			return "", ErrSaltUpstream
		}
		t.Master.credential, err = keyring.SealCredential(s.key, "master/"+s.environment+"/"+strconv.FormatInt(t.Master.ID, 10), pass)
		if err != nil {
			return "", ErrSaltUpstream
		}
	}
	return s.minionStatus(ctx, *t, true)
}

func (s *SaltBackend) minionStatus(ctx context.Context, target SaltTarget, strict bool) (string, error) {

	token, err := s.token(ctx, target.Master, nil)
	if err != nil {
		return "unregistered", err
	}
	status, code, err := s.checkMinionStatusWithToken(ctx, target, token.value, strict)
	if code == http.StatusUnauthorized {
		token, err = s.token(ctx, target.Master, token)
		if err != nil {
			return "unregistered", err
		}
		status, _, err = s.checkMinionStatusWithToken(ctx, target, token.value, strict)
	}
	return status, err
}

func (s *SaltBackend) checkMinionStatusWithToken(ctx context.Context, target SaltTarget, token string, strict bool) (string, int, error) {
	body := []map[string]any{
		{"client": "local", "fun": "test.ping", "tgt_type": "list", "tgt": []string{target.Minion}},
		{"client": "wheel", "fun": "key.list_all", "match": target.Minion},
	}
	var out struct {
		Return []json.RawMessage `json:"return"`
	}
	code, err := s.request(ctx, target.Master, "/", token, body, &out)
	if err != nil || code != http.StatusOK || len(out.Return) == 0 {
		if strict || code == http.StatusUnauthorized {
			return "unregistered", code, ErrSaltUpstream
		}
		// Fallback to direct test.ping in case master restricts wheel calls.
		online, pCode, pErr := s.ping(ctx, target, token)
		if pErr != nil {
			return "unregistered", pCode, pErr
		}
		if online {
			return "ok", pCode, nil
		}
		return "timeout", pCode, nil
	}

	if strict && len(out.Return) > 2 {
		return "", code, ErrSaltUpstream
	}
	haveKeys := false
	state := "unregistered"
	if len(out.Return) >= 2 {
		var wheelWrap struct {
			Data struct {
				Return struct {
					Minions         []string `json:"minions"`
					MinionsRejected []string `json:"minions_rejected"`
					MinionsDenied   []string `json:"minions_denied"`
				} `json:"return"`
			} `json:"data"`
		}
		if json.Unmarshal(out.Return[1], &wheelWrap) == nil {
			r := wheelWrap.Data.Return
			haveKeys = r.Minions != nil || r.MinionsRejected != nil || r.MinionsDenied != nil
			hasAccept := slices.Contains(r.Minions, target.Minion)
			hasReject := slices.Contains(r.MinionsRejected, target.Minion)
			hasDeny := slices.Contains(r.MinionsDenied, target.Minion)
			switch {
			case hasDeny:
				state = "denied"
			case hasAccept && hasReject:
				state = "duplicateReg"
			case hasAccept:
				state = "registered"
			case hasReject:
				state = "rejected"
			}
		}
	}

	var pingMap map[string]any
	if strict {
		if json.Unmarshal(out.Return[0], &pingMap) != nil || pingMap == nil || len(pingMap) > 1 {
			return "", code, ErrSaltUpstream
		}
		v, found := pingMap[target.Minion]
		if len(pingMap) > 0 && !found {
			return "", code, ErrSaltUpstream
		}
		if v == true || v == "true" {
			return "ok", code, nil
		}
		if !haveKeys {
			return "", code, ErrSaltUpstream
		}
		if state == "registered" && (!found || v == false || v == "false") {
			state = "timeout"
		}
		return state, code, nil
	}
	if json.Unmarshal(out.Return[0], &pingMap) == nil {
		if val, ok := pingMap[target.Minion]; ok {
			switch v := val.(type) {
			case bool:
				if v {
					return "ok", code, nil
				}
				if state == "registered" || state == "unregistered" {
					state = "timeout"
				}
			case string:
				if strings.EqualFold(strings.TrimSpace(v), "true") {
					return "ok", code, nil
				}
				if state == "registered" {
					state = "timeout"
				}
			}
		} else if state == "registered" {
			state = "timeout"
		}
	}
	return state, code, nil
}

// CheckRegisteredFileHash implements 1.9.13.535 SaltFileCheck (file.check_hash)
// strictly confined under /opt/hiops/files/.
func (s *SaltBackend) CheckRegisteredFileHash(ctx context.Context, target SaltTarget, destination, expectedHash string) (bool, error) {
	if !validSaltFileTarget(target) || !ValidSaltManagedPath(destination) || !ValidSaltHashArg(expectedHash) {
		return false, ErrSaltFileInvalid
	}
	call := saltFileLocal(target.Minion, "file.check_hash", []string{destination, strings.TrimSpace(expectedHash)}, nil)
	results, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return false, err
	}
	raw, ok := results[target.Minion]
	if !ok {
		return false, nil
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, nil
	}
	var strVal string
	if json.Unmarshal(raw, &strVal) == nil {
		return strings.EqualFold(strings.TrimSpace(strVal), "true"), nil
	}
	return false, nil
}

// WriteRegisteredFileBytes writes bounded raw bytes (up to MaxSaltRemoteCopyBytes)
// to a target Salt 3008.6 minion under /opt/hiops/files/ via file.makedirs +
// hashutil.base64_decodefile and verifies the landed SHA-256 via file.stats
// (follow_symlinks=False). This enables cross-master file.remote_copy without
// shared /srv/salt storage.
func (s *SaltBackend) WriteRegisteredFileBytes(ctx context.Context, target SaltTarget, destination string, data []byte, expectedSHA256 string) error {
	if !validSaltFileTarget(target) || !ValidSaltManagedPath(destination) || len(data) > MaxSaltRemoteCopyBytes || !saltFileDigest.MatchString(expectedSHA256) {
		return ErrSaltFileInvalid
	}
	dir := path.Dir(destination)
	if dir != "" && dir != "/" {
		mk := saltFileLocal(target.Minion, "file.makedirs", []string{dir + "/"}, nil)
		if _, err := s.fileReturns(ctx, target, mk); err != nil {
			return err
		}
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	writeCall := saltFileLocal(target.Minion, "hashutil.base64_decodefile", []string{encoded, destination}, nil)
	results, err := s.fileReturns(ctx, target, writeCall)
	if err != nil {
		return err
	}
	if raw, ok := results[target.Minion]; !ok || len(raw) == 0 {
		return ErrSaltFileLookupUnavailable
	}
	st, err := s.fileStats(ctx, target, destination, false, true)
	if err != nil {
		return err
	}
	if st.Type != "file" || st.Target != destination || st.Size != int64(len(data)) || st.Sum != expectedSHA256 {
		return ErrSaltFileSourceMismatch
	}
	return nil
}
