package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// IACScriptNodeBinder returns stable deployment identities of the actor's
// authorized targets and holds those nodes through the caller's transaction.
type IACScriptNodeBinder func(ctx context.Context, tx *sql.Tx, environment, app, actor string, hosts []string) (map[string]string, error)

func iacScriptActor(ctx context.Context, job document) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, IACJobPrefix+"/create", nil)
	r.SetPathValue("project", job.string("project"))
	r.Header.Set("appid", job.string("appid"))
	r.Header.Set("userid", job.string("createdBy"))
	r.Header.Set("LiveOps-Role", "admin")
	return r
}

func (s service) iacScriptNodes(ctx context.Context, tx *sql.Tx, job document, hosts []string) (map[string]string, error) {
	if job.string("scriptStrongBinding") == "true" {
		if s.bindIACScriptNodes == nil {
			return nil, nil
		}
		return s.bindIACScriptNodes(ctx, tx, job.string("project"), job.string("appid"), job.string("createdBy"), hosts)
	}
	// Older embedders have the original authorization hook but no node IDs.
	if s.checkManagedTargets == nil || s.bindIACScriptNodes != nil {
		return nil, nil
	}
	allowed, err := s.checkManagedTargets(iacScriptActor(ctx, job), hosts)
	if err != nil || !allowed {
		return nil, err
	}
	nodes := make(map[string]string, len(hosts))
	for _, host := range hosts {
		nodes[host] = resourceNetworkID("iac-script-legacy-target", job.string("project"), job.string("appid"), host)
	}
	return nodes, nil
}

func (c *CloudRuntime) iacScriptGateway() string {
	return resourceNetworkID("iac-script-gateway", c.endpoint, c.catalog.SaltMasterAppID, c.catalog.SaltAPIKey, c.catalog.SaltLoginKey,
		filepath.Clean(c.catalog.SaltScriptRoot))
}

func iacScriptDigest(content string) string {
	v := sha256.Sum256([]byte(content))
	return hex.EncodeToString(v[:])
}

func iacScriptRegistrationOutputs(names []string) string {
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	return resourceNetworkID(ordered...)
}

func writeIACScriptStage(root *os.Root, name, script string) (string, error) {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return "", modelError("无法准备 Salt 主控共享脚本")
	}
	_, writeErr := file.WriteString(script)
	syncErr := file.Sync()
	info, statErr := file.Stat()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, statErr, closeErr); err != nil {
		if current, lstatErr := root.Lstat(name); lstatErr == nil && info != nil && os.SameFile(info, current) {
			_ = root.Remove(name)
		}
		return "", modelError("无法写入 Salt 主控共享脚本")
	}
	identity := packageFileIdentity(info)
	if identity == "" {
		return "", modelError("无法核对 Salt 主控共享脚本身份")
	}
	return identity, nil
}

func validIACScriptStageName(sub document) bool {
	return validCloudComputeID(sub.string("id")) && sub.string("scriptFile") == "liveops-"+sub.string("id")+".sh"
}

func (c *CloudRuntime) iacScriptRegistration(job document) (saltCommandRegistration, bool) {
	key := saltCommandKey{project: job.string("project"), app: job.string("appid"), user: job.string("execUser")}
	digest, err := hex.DecodeString(job.string("scriptSHA256"))
	if err != nil || len(digest) != sha256.Size || c.iacScriptGateway() != job.string("scriptGateway") ||
		filepath.Clean(c.catalog.SaltScriptRoot) != job.string("scriptRoot") {
		return saltCommandRegistration{}, false
	}
	copy(key.digest[:], digest)
	entry, ok := c.saltCommands[key]
	return entry, ok && job.string("scriptOutputsSHA256") == iacScriptRegistrationOutputs(entry.Outputs)
}

func scriptStageMatches(cloud *CloudRuntime, job, sub document, registration saltCommandRegistration) bool {
	if !validIACScriptStageName(sub) || sub.string("scriptIdentity") == "" {
		return false
	}
	bindings := objectField(sub, iacScriptOutputBindings)
	if _, exists := sub[iacScriptOutputBindings]; exists && len(bindings) == 0 {
		return false
	}
	for _, raw := range bindings {
		if name, ok := raw.(string); !ok || !slices.Contains(registration.Outputs, name) {
			return false
		}
	}
	expected := compileIACScriptOutputs(registration.Content, sub.string("id"), bindings)
	if iacScriptDigest(expected) != sub.string("scriptStageSHA256") {
		return false
	}
	root, err := os.OpenRoot(cloud.catalog.SaltScriptRoot)
	if err != nil {
		return false
	}
	defer root.Close()
	name := sub.string("scriptFile")
	info, err := root.Lstat(name)
	if err != nil || packageFileIdentity(info) != sub.string("scriptIdentity") || info.Size() != int64(len(expected)) {
		return false
	}
	ok, err := packageFileMatches(root, name, sub.string("scriptStageSHA256"))
	if err != nil || !ok {
		return false
	}
	current, err := root.Lstat(name)
	return err == nil && packageFileIdentity(current) == sub.string("scriptIdentity")
}

func (s service) iacScriptNodeMatches(ctx context.Context, tx *sql.Tx, job, sub document) (bool, error) {
	host := sub.string("host")
	hosts, err := readIACHosts(job["scriptHosts"])
	if err != nil || !slices.Contains(hosts, host) || sub.string("scriptNodeBinding") == "" {
		return false, nil
	}
	if job.string("scriptStrongBinding") == "true" {
		hosts = []string{host}
	}
	nodes, err := s.iacScriptNodes(ctx, tx, job, hosts)
	return nodes[host] == sub.string("scriptNodeBinding"), err
}

func (s service) claimIACScript(ctx context.Context, cloud *CloudRuntime, job, candidate document, claim bool) (document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := readStoredIACScriptJob(ctx, tx, job.string("project"), job.string("appid"), job.string("id"))
	if err != nil || current == nil || current.string("scriptDeadline") == "" || current.string("createdBy") != job.string("createdBy") || current.string("project") != job.string("project") {
		return nil, err
	}
	sub, err := findIACPackageSub(ctx, tx, current, candidate.string("id"))
	if err != nil || sub == nil || sub.string("project") != current.string("project") || sub.string("status") != "queued" || sub.string("jid") != "" {
		return nil, err
	}
	deadline, err := time.Parse(time.RFC3339Nano, current.string("scriptDeadline"))
	if err != nil || !time.Now().Before(deadline) {
		return nil, nil
	}
	entry, registered := cloud.iacScriptRegistration(current)
	nodeOK, err := s.iacScriptNodeMatches(ctx, tx, current, sub)
	if err != nil {
		return nil, err
	}
	if !registered || !nodeOK || !scriptStageMatches(cloud, current, sub, entry) {
		sub["status"] = "fail"
		setIACLog(sub, "calling", "脚本登记、暂存文件或节点授权已变更")
		if err := saveDocument(ctx, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
			return nil, err
		}
		return nil, aggregateIACJob(ctx, tx, current.string("appid"), current.string("id"))
	}
	if !claim {
		return sub, nil
	}
	sub["status"], sub["sentAt"] = "dispatching", workerTimestamp(time.Now())
	if err := saveDocument(ctx, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return sub, nil
}

func (s service) dispatchIACScript(ctx context.Context, cloud *CloudRuntime, job, candidate document) error {
	if cloud == nil || !cloud.saltDirectoryReady() {
		return nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, job.string("scriptDeadline"))
	if err != nil || !time.Now().Before(deadline) {
		return nil
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	sub, err := s.claimIACScript(ctx, cloud, job, candidate, false)
	if err != nil || sub == nil {
		return err
	}
	host, script := sub.string("host"), sub.string("scriptFile")
	payload := document{"client": "local_async", "fun": "cmd.script", "type": "script", "tgt": []string{host},
		"arg": []string{"salt://script/" + script, "runas=" + job.string("execUser")}}
	var claimed document
	result, err := cloud.saltMasterOperationBefore(ctx, "script", payload, func(ctx context.Context) (bool, error) {
		var claimErr error
		claimed, claimErr = s.claimIACScript(ctx, cloud, job, sub, true)
		return claimed != nil && claimErr == nil, claimErr
	})
	if claimed == nil {
		if errors.Is(err, errPackageNotSent) {
			return nil
		}
		return err
	}
	jid, state, message := "", "unconfirmed", "提交后未收到 Salt 主控有效回执，等待到期核对"
	if err == nil {
		jid, err = saltAcceptedJob(result, host)
	}
	if err == nil {
		state, message = "running", "原 Salt 主控已确认作业"
		claimed["jid"] = jid
	} else {
		var rejected runtimeOperationRejected
		if errors.As(err, &rejected) {
			state, message = "fail", "原 Salt 主控已明确拒绝脚本提交"
		}
	}
	claimed["status"] = state
	setIACLog(claimed, "calling", message)
	return s.persistIACSubJob(ctx, job, claimed, "dispatching")
}
