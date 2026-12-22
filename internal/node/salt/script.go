package salt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/recordformat"

	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxSaltScriptResponse = 1 << 20
	maxSaltScriptOutput   = 256 << 10
)

var (
	saltRunAsPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,32}$`)
	saltEnvPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
)

// SaltScriptRequest describes a validated, registered script or built-in
// read-only check to execute on a Salt 3008.6 Minion.
type SaltScriptRequest struct {
	BuiltinCheck string
	ScriptType   string
	Script       string
	Source       string
	Digest       string
	RunAs        string
	Timeout      int
	Env          map[string]string
	Args         string
}

type SaltScriptResult struct {
	State   SaltFileResult `json:"state"`
	PID     int            `json:"pid"`
	RetCode int            `json:"retcode"`
	Stdout  string         `json:"stdout"`
	Stderr  string         `json:"stderr"`
}

func ValidSaltScriptSource(source string) bool {
	return validSaltFilePath(source, "salt://script/")
}

func (s *SaltBackend) scriptJobProof(target SaltTarget, jid, scopeKey string) string {
	key, err := hex.DecodeString(s.key)
	if err != nil || len(key) != 32 {
		return ""
	}
	scope, _ := json.Marshal([]string{recordformat.V1().Receipt.Script, s.environment, target.Grant, target.AssetID,
		target.Name, target.IP, target.Minion, strconv.FormatInt(target.Master.ID, 10), strconv.FormatInt(target.Master.Revision, 10),
		target.Master.endpoint, jid, scopeKey})
	proof := hmac.New(sha256.New, key)
	_, _ = proof.Write(scope)
	return hex.EncodeToString(proof.Sum(nil))
}

func saltScriptLowstate(target SaltTarget, req SaltScriptRequest, async bool) (saltFileLowstate, string, error) {
	var empty saltFileLowstate
	if !validSaltFileTarget(target) || req.Timeout < 1 || req.Timeout > 9999 {
		return empty, "", ErrSaltFileInvalid
	}
	if req.RunAs != "" && !saltRunAsPattern.MatchString(req.RunAs) {
		return empty, "", ErrSaltFileInvalid
	}
	if len(req.Env) > 64 {
		return empty, "", ErrSaltFileInvalid
	}
	for k, v := range req.Env {
		if !saltEnvPattern.MatchString(k) || len(v) > 2048 || strings.ContainsRune(v, 0) {
			return empty, "", ErrSaltFileInvalid
		}
	}
	if strings.ContainsRune(req.Args, 0) || len(req.Args) > 4096 {
		return empty, "", ErrSaltFileInvalid
	}
	modes := 0
	if req.BuiltinCheck != "" {
		modes++
	}
	if req.Script != "" {
		modes++
	}
	if req.Source != "" {
		modes++
	}
	if modes != 1 {
		return empty, "", ErrSaltFileInvalid
	}
	kwargs := map[string]any{"timeout": req.Timeout}
	if req.RunAs != "" {
		kwargs["runas"] = req.RunAs
	}
	if len(req.Env) > 0 {
		kwargs["env"] = req.Env
	}
	var call saltFileLowstate
	var scopeKey string
	switch {
	case req.BuiltinCheck != "":
		switch req.BuiltinCheck {
		case "hostname", "uptime", "uname -s", "uname -m":
		default:
			return empty, "", ErrSaltFileInvalid
		}
		if len(req.Env) != 0 || req.Args != "" {
			return empty, "", ErrSaltFileInvalid
		}
		kwargs["shell"] = "/bin/sh"
		call = saltFileLocal(target.Minion, "cmd.run_all", []string{req.BuiltinCheck}, kwargs)
		scopeKey = "check:" + req.BuiltinCheck
	case req.Script != "":
		if len(req.Script) > 128<<10 || strings.ContainsRune(req.Script, 0) || !saltFileDigest.MatchString(req.Digest) {
			return empty, "", ErrSaltFileInvalid
		}
		sum := sha256.Sum256([]byte(req.Script))
		if hex.EncodeToString(sum[:]) != req.Digest {
			return empty, "", ErrSaltFileSourceMismatch
		}
		var cmd string
		switch strings.ToLower(req.ScriptType) {
		case "sh":
			cmd = "/bin/sh -s"
		case "shell":
			cmd = "bash -s"
		case "python", "python3":
			cmd = "python3 -"
		default:
			return empty, "", ErrSaltFileInvalid
		}
		kwargs["stdin"] = req.Script
		call = saltFileLocal(target.Minion, "cmd.run_all", []string{cmd}, kwargs)
		scopeKey = "digest:" + req.Digest
	default:
		if !ValidSaltScriptSource(req.Source) || !saltFileDigest.MatchString(req.Digest) {
			return empty, "", ErrSaltFileInvalid
		}
		kwargs["saltenv"] = "base"
		if req.Args != "" {
			kwargs["args"] = req.Args
		}
		call = saltFileLocal(target.Minion, "cmd.script", []string{req.Source}, kwargs)
		scopeKey = "source:" + req.Source + ":" + req.Digest
	}
	if async {
		call.Client = "local_async"
	}
	return call, scopeKey, nil
}

// SourceScriptDigest verifies a salt://script/... source on the Salt fileserver
// using cp.hash_file and returns its lower-case SHA-256 digest.
func (s *SaltBackend) SourceScriptDigest(ctx context.Context, target SaltTarget, source string) (string, error) {
	if !validSaltFileTarget(target) || !ValidSaltScriptSource(source) {
		return "", ErrSaltFileInvalid
	}
	return s.sourceDigest(ctx, target, source)
}

func (s *SaltBackend) SubmitRegisteredScript(ctx context.Context, target SaltTarget, req SaltScriptRequest, beforeSubmit ...func(context.Context) error) (SaltFileJob, error) {
	var empty SaltFileJob
	if len(beforeSubmit) > 1 {
		return empty, ErrSaltFileInvalid
	}
	call, scopeKey, err := saltScriptLowstate(target, req, true)
	if err != nil {
		return empty, err
	}
	if s.scriptJobProof(target, "", scopeKey) == "" {
		return empty, ErrSaltFileInvalid
	}
	prepare := func(ctx context.Context) error {
		if req.Source != "" {
			actual, err := s.sourceDigest(ctx, target, req.Source)
			if err != nil {
				return ErrSaltFileNotSent
			}
			if actual != req.Digest {
				return ErrSaltFileSourceMismatch
			}
		}
		if len(beforeSubmit) == 1 && beforeSubmit[0] != nil {
			if err := beforeSubmit[0](ctx); err != nil {
				return errors.Join(ErrSaltFileNotSent, err)
			}
		}
		return nil
	}
	var receipt saltFileEnvelope
	status, attempted, err := s.fileRequest(ctx, target.Master, call, &receipt, prepare)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return empty, ErrSaltFileRejected
	}
	if !attempted {
		if errors.Is(err, ErrSaltFileNotSent) {
			return empty, err
		}
		return empty, ErrSaltFileNotSent
	}
	if err != nil || status != http.StatusOK || len(receipt.Return) != 1 {
		return empty, ErrSaltFileUnconfirmed
	}
	var published map[string]json.RawMessage
	if json.Unmarshal(receipt.Return[0], &published) != nil || published == nil {
		return empty, ErrSaltFileUnconfirmed
	}
	if len(published) == 0 {
		return empty, ErrSaltFileRejected
	}
	var jid string
	var minions []string
	if json.Unmarshal(published["jid"], &jid) != nil || !saltFileJID.MatchString(jid) ||
		json.Unmarshal(published["minions"], &minions) != nil || len(minions) != 1 || minions[0] != target.Minion {
		return empty, ErrSaltFileUnconfirmed
	}
	return SaltFileJob{JID: jid, Proof: s.scriptJobProof(target, jid, scopeKey)}, nil
}

func (s *SaltBackend) RunRegisteredScriptSync(ctx context.Context, target SaltTarget, req SaltScriptRequest) (SaltScriptResult, error) {
	var empty SaltScriptResult
	call, _, err := saltScriptLowstate(target, req, false)
	if err != nil {
		return empty, err
	}
	prepare := func(ctx context.Context) error {
		if req.Source != "" {
			actual, err := s.sourceDigest(ctx, target, req.Source)
			if err != nil {
				return ErrSaltFileNotSent
			}
			if actual != req.Digest {
				return ErrSaltFileSourceMismatch
			}
		}
		return nil
	}
	var envelope saltFileEnvelope
	status, attempted, err := s.fileRequestWithLimit(ctx, target.Master, call, &envelope, prepare, maxSaltScriptResponse)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return empty, ErrSaltFileRejected
	}
	if !attempted {
		if errors.Is(err, ErrSaltFileNotSent) {
			return empty, err
		}
		return empty, ErrSaltFileNotSent
	}
	if err != nil || status != http.StatusOK || len(envelope.Return) != 1 {
		return empty, ErrSaltFileUnconfirmed
	}
	var results map[string]json.RawMessage
	if json.Unmarshal(envelope.Return[0], &results) != nil || results == nil || len(results) != 1 || results[target.Minion] == nil {
		return empty, ErrSaltFileUnconfirmed
	}
	return decodeSaltScriptReturn(results[target.Minion])
}

func (s *SaltBackend) LookupRegisteredScript(ctx context.Context, target SaltTarget, job SaltFileJob, scopeKey string) (SaltScriptResult, error) {
	var empty SaltScriptResult
	if !validSaltFileTarget(target) || !saltFileJID.MatchString(job.JID) || !saltFileDigest.MatchString(job.Proof) || scopeKey == "" ||
		!hmac.Equal([]byte(job.Proof), []byte(s.scriptJobProof(target, job.JID, scopeKey))) {
		return empty, ErrSaltFileInvalid
	}
	call := saltFileLowstate{Client: "runner", Function: "jobs.lookup_jid", JID: job.JID}
	results, err := s.fileReturnsWithLimit(ctx, target, call, maxSaltScriptResponse)
	if err != nil {
		return empty, err
	}
	if len(results) == 0 {
		return SaltScriptResult{State: SaltFilePending}, nil
	}
	return decodeSaltScriptReturn(results[target.Minion])
}

func decodeSaltScriptReturn(raw json.RawMessage) (SaltScriptResult, error) {
	var out SaltScriptResult
	if len(raw) == 0 || string(raw) == "null" {
		return out, ErrSaltFileLookupUnavailable
	}
	if string(raw) == "false" {
		return SaltScriptResult{State: SaltFileFailed, RetCode: -1, Stderr: "Salt Minion returned false"}, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return SaltScriptResult{State: SaltFileFailed, RetCode: -1, Stderr: trimSaltText(text)}, nil
	}
	var payload struct {
		PID        int    `json:"pid"`
		RetCode    *int   `json:"retcode"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		CacheError bool   `json:"cache_error"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return out, ErrSaltFileLookupUnavailable
	}
	if payload.CacheError {
		return SaltScriptResult{State: SaltFileFailed, RetCode: -1, Stderr: "Salt script cache error"}, nil
	}
	if payload.RetCode == nil {
		return out, ErrSaltFileLookupUnavailable
	}
	out.PID = payload.PID
	out.RetCode = *payload.RetCode
	out.Stdout = trimSaltText(payload.Stdout)
	out.Stderr = trimSaltText(payload.Stderr)
	if out.RetCode == 0 {
		out.State = SaltFileSucceeded
	} else {
		out.State = SaltFileFailed
	}
	return out, nil
}

func trimSaltText(value string) string {
	value = strings.ReplaceAll(value, "\x00", "")
	if len(value) > maxSaltScriptOutput {
		value = strings.ToValidUTF8(value[:maxSaltScriptOutput], "")
	}
	return value
}
