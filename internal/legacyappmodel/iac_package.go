package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"liveops/internal/legacycmdb"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const iacPackageExecutor = "salt-application"
const managedIACPackageExecutor = "iac-package-v2"

func isIACPackageExecutor(v string) bool {
	return v == iacPackageExecutor || v == managedIACPackageExecutor
}

func (s service) executeLegacyIACPackage(r *http.Request, in document) (reply, error) {
	app, actor := appID(r), r.Header.Get("userid")
	if !strings.EqualFold(in.string("type"), "applicationDeploy") || app == "" || actor == "" {
		return reply{}, modelError("IaC 应用部署类型或应用无效")
	}
	name := in.string("name")
	bootstrap, packages := objectField(in, "bootstrap"), objectField(in, "packages")
	mode := strings.ToLower(bootstrap.string("type"))
	if strings.TrimSpace(name) == "" || len(name) > 255 || (mode != "http-upload" && mode != "http-direct") {
		return reply{}, modelError("请指定部署任务名称及已登记的部署包来源")
	}
	hosts, err := iacPackageHosts(objectField(packages, "hosts"))
	if err != nil {
		return reply{}, err
	}
	if err := validateIACPackageCleanupHosts(in, objectField(packages, "hosts")); err != nil {
		return reply{}, err
	}
	environment := r.PathValue("project")
	if selected, exists := packages["environmentId"]; exists && selected != environment {
		return reply{}, modelError("申请的环境与当前作业环境不一致")
	}
	cloud := s.provider.iacPackageCloud(environment, app)
	if s.checkManagedTargets == nil || s.bindPackageNodes == nil || cloud == nil {
		return reply{}, modelError("未配置已登记节点的 Salt 文件执行器")
	}
	if !cloud.saltDirectoryReady() || !filepath.IsAbs(cloud.catalog.SaltFileRoot) {
		return reply{}, modelError("未配置 Salt 文件与脚本共享目录")
	}
	user := packages.string("executedBy")
	reg, err := cloud.registeredSaltCommand(r, user, packages.string("command"))
	if err != nil {
		return reply{}, err
	}
	bundle := reg.Package
	if bundle == nil || !bundle.admitsSource(mode, bootstrap.string("fromUrl")) || bundle.Target != bootstrap.string("toPath") ||
		bundle.Name != packages.string("name") || bundle.Type != packages.string("type") {
		return reply{}, modelError("提交的文件或远端目标与登记契约不匹配")
	}
	ok, err := s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !ok {
		return reply{}, modelError("当前环境未授权执行这些节点")
	}
	ctx := r.Context()
	registered, err := s.resolvePackageHosts(ctx, environment, actor, hosts, objectField(packages, "hosts"), objectField(objectField(in, "policies"), "hosts"))
	if err != nil {
		return reply{}, err
	}
	health, err := cloud.saltMasterOperation(ctx, "saltstack", document{"fun": "test.ping", "client": "local", "type": "saltstack", "tgt": hosts})
	if err != nil {
		return reply{}, err
	}
	nodes := health.objects("return")
	if len(nodes) != 1 {
		return reply{}, modelError("原 IaC 提供方健康响应无效")
	}
	for _, host := range hosts {
		if nodes[0][host] != true {
			return reply{}, modelError("部分授权节点无法接通")
		}
	}
	id := uuid()
	fileRoot, err := os.OpenRoot(cloud.catalog.SaltFileRoot)
	if err != nil {
		return reply{}, modelError("Salt 主控文件目录不可用")
	}
	defer fileRoot.Close()
	scriptRoot, err := os.OpenRoot(cloud.catalog.SaltScriptRoot)
	if err != nil {
		return reply{}, modelError("Salt 主控脚本目录不可用")
	}
	defer scriptRoot.Close()
	sourceFile, script := iacStageFileName(id, bundle.Name), "package-"+id+".sh"
	fixed := false
	var stages []*iacPreAdmissionFile
	finishStages := func() {
		if len(stages) == 0 {
			return
		}
		for _, stage := range stages {
			defer stage.stages.Close()
			defer stage.close()
		}
		committed := fixed
		if !fixed {
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			var lookupErr error
			committed, lookupErr = s.iacPackageAccepted(recovery, id)
			if lookupErr != nil {
				return // Leave the evidence for the environment worker.
			}
		}
		for _, stage := range stages {
			_ = stage.discard(committed)
		}
	}
	defer finishStages()
	stage, err := beginIACStage(fileRoot, environment, app, iacPreAdmissionIntentRecord{id, sourceFile, bundle.SHA256}, false)
	if err != nil {
		return reply{}, modelError("无法准备部署包暂存目录")
	}
	stages = append(stages, stage)
	if err := stageRegisteredIACPackage(ctx, fileRoot, stage.work, iacPreAdmissionAnchor, *bundle, mode); err != nil {
		return reply{}, err
	}
	stagedScript, err := beginIACStage(scriptRoot, environment, app, iacPreAdmissionIntentRecord{id, script, reg.SHA256}, true)
	if err != nil {
		return reply{}, modelError("无法准备部署脚本暂存目录")
	}
	stages = append(stages, stagedScript)
	if err := writeSaltScript(stagedScript.work, iacPreAdmissionAnchor, reg.Content); err != nil {
		return reply{}, err
	}
	if err := stage.publish(); err != nil {
		return reply{}, modelError("无法发布已核验的部署包")
	}
	if err := stagedScript.publish(); err != nil {
		return reply{}, modelError("无法发布已核验的部署脚本")
	}
	ok, err = s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !ok {
		return reply{}, modelError("节点或环境授权已变更")
	}
	now := time.Now().Format(timeFormat)
	order := document{"id": id, "appid": app, "executor": managedIACPackageExecutor, "type": "applicationDeploy",
		"project": r.PathValue("project"), "name": name, "createdBy": actor, "createdDate": now, "lastUpdatedDate": now,
		"status": "running", "timeout": 300, "packageFile": sourceFile, "packageTarget": bundle.Target, "scriptFile": script,
		"execUser": user, "outputs": document{}, "hostRegistrationState": "active", "packageDeadline": workerTimestamp(time.Now().Add(300 * time.Second)),
		"packageGateway": cloud.iacPackageGateway(), "packageSourceFingerprint": bundle.sourceFingerprint(mode), "bootstrapType": mode,
		"packageSHA256": bundle.SHA256, "scriptSHA256": reg.SHA256}
	children, err := s.reserveIACPackage(ctx, order, registered, *bundle)
	if err != nil {
		return reply{}, err
	}
	fixed = true
	finishStages()
	stages = nil
	for _, sub := range children {
		if err := s.dispatchManagedPackageStage(ctx, cloud, order, sub, false); err != nil {
			// The durable queue already owns this job. Return its ID even
			// when a login, DB observation or request context is interrupted.
			break
		}
	}
	s.record(r, "iac.job.execJob", id)
	return reply{Code: "200", Fields: document{"jobId": id}}, nil
}

// A cleanup list is an optional subset of the machines submitted with this
// job. It cannot introduce a second host or change its network address.
func validateIACPackageCleanupHosts(in, requested document) error {
	raw, present := in["policies"]
	if !present || raw == nil {
		return nil
	}
	policies := objectField(in, "policies")
	if policies == nil {
		return modelError("IaC 主机清理策略须为对象")
	}
	raw, present = policies["hosts"]
	if !present || raw == nil {
		return nil
	}
	cleanup := objectField(policies, "hosts")
	if cleanup == nil || len(cleanup) > len(requested) {
		return modelError("清理清单超出本次作业申请的主机范围")
	}
	for host, value := range cleanup {
		actual, ok := value.(string)
		approved, found := requested[host].(string)
		if !ok || !found {
			return modelError("清理主机未在本次作业中申请")
		}
		a, ea := netip.ParseAddr(actual)
		b, eb := netip.ParseAddr(approved)
		if ea != nil || eb != nil || a.Zone() != "" || b.Zone() != "" || a.Unmap() != b.Unmap() {
			return modelError("清理主机地址与本次作业申请不符")
		}
	}
	return nil
}

func iacPackageHosts(hosts document) ([]string, error) {
	if len(hosts) == 0 || len(hosts) > 100 {
		return nil, modelError("IaC 应用部署主机列表无效")
	}
	names := make([]string, 0, len(hosts))
	for host := range hosts {
		if _, err := netip.ParseAddr(hosts.string(host)); !validCloudComputeID(host) || err != nil {
			return nil, modelError("IaC 应用部署节点名称或地址无效")
		}
		names = append(names, host)
	}
	slices.Sort(names)
	return names, nil
}

func iacStageFileName(id, name string) string {
	prefix := "job-" + id + "-"
	if len(prefix)+len(name) <= 255 {
		return prefix + name
	}
	return prefix + resourceNetworkID(name)
}

func stageIACPackage(root *os.Root, target string, spec saltPackageRegistration) error {
	return stageIACPackageFrom(root, root, target, spec)
}

func stageIACPackageFrom(sourceRoot, root *os.Root, target string, spec saltPackageRegistration) error {
	source, err := sourceRoot.Open(spec.Path)
	if err != nil {
		return modelError("已登记部署包不可读")
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return modelError("已登记部署包不是有效文件")
	}
	f, err := root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return modelError("无法准备 Salt 共享部署包")
	}
	digest := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, digest), io.LimitReader(source, info.Size()+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n != info.Size() || hex.EncodeToString(digest.Sum(nil)) != spec.SHA256 {
		_ = root.Remove(target)
		return modelError("部署包无法读取或内容摘要与登记不同")
	}
	return nil
}

func (c *CloudRuntime) submitSaltPackage(ctx context.Context, hostname, filename, target string) (string, error) {
	data, err := c.saltMasterOperation(ctx, "saltstack", document{"client": "local_async", "fun": "cp.get_file", "type": "saltstack",
		"tgt": []string{hostname}, "arg": []string{"salt://file/" + filename, target}})
	if err != nil {
		return "", err
	}
	return saltAcceptedJob(data, hostname)
}

func (s service) reserveIACPackage(ctx context.Context, order document, hosts []legacycmdb.DeploymentHost, bundle saltPackageRegistration) ([]document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	id, app := order.string("id"), order.string("appid")
	if err := s.confirmPackageNodes(ctx, tx, order.string("project"), order.string("createdBy"), hosts); err != nil {
		return nil, err
	}
	if err := legacycmdb.ReserveDeploymentHosts(ctx, tx, order.string("project"), app, id, order.string("createdBy"), hosts); err != nil {
		return nil, err
	}
	modelID := resourceNetworkID("iac-package-model", app, id)
	order["amId"] = modelID
	model := document{"amId": modelID, "appId": app, "amName": order["name"], "amVersion": id[:8], "share": "N", "amType": "app",
		"appName": "undefault", "createBy": order["createdBy"], "lasteUpdateBy": order["createdBy"], "lasteUpadteDate": order["createdDate"], "createDate": order["createdDate"], "deployNum": "1",
		"stepParams": []document{{"name": "host", "type": "hosts", "desc": "[文件分发]-[脚本执行]步骤使用参数."}},
		"steps": []document{{"stepName": "文件分发", "stepType": "sendFile", "appid": app, "hostInfos": "${host}", "filePath": bundle.Name, "targetPath": bundle.Target, "execUser": order["execUser"], "sha256": bundle.SHA256},
			{"stepName": "脚本执行", "stepType": "script", "appid": app, "hostInfos": "${host}", "execUser": order["execUser"], "scriptParams": []document{}, "registeredScriptSHA256": order["scriptSHA256"]}}}
	if err := saveDocument(ctx, tx, modelFamily, modelID, model); err != nil {
		return nil, err
	}
	cloud := s.provider.iacPackageCloud(order.string("project"), app)
	if cloud == nil || cloud.iacPackageGateway() != order.string("packageGateway") {
		return nil, modelError("部署连接已变更")
	}
	if err := savePackageStaging(ctx, tx, cloud, order); err != nil {
		return nil, err
	}
	if err := saveDocument(ctx, tx, iacJobFamily, id, order); err != nil {
		return nil, err
	}
	children := make([]document, 0, len(hosts))
	for _, host := range hosts {
		subID := uuid()
		sub := document{"id": subID, "appid": app, "parentJobId": id, "host": host.Name, "status": "queued",
			"phase": "file", "logs": []document{}, "createdDate": order["createdDate"], "lastUpdatedDate": order["createdDate"]}
		if err := saveDocument(ctx, tx, iacSubJobFamily, subID, sub); err != nil {
			return nil, err
		}
		children = append(children, sub)
	}
	mirror := document{"jobId": id, "appId": app, "jobName": order["name"], "amName": order["name"], "amType": "app",
		"pluginType": "saltstack", "executor": managedIACPackageExecutor, "amId": modelID, "amVersion": model["amVersion"], "environmentId": order["project"], "regions": "iacHost", "status": order["status"], "timeOut": "300", "createBy": order["createdBy"],
		"createDate": order["createdDate"], "startDate": order["createdDate"], "taskList": []document{}}
	if err := saveDocument(ctx, tx, modelJobFamily, id, mirror); err != nil {
		return nil, err
	}
	return children, tx.Commit()
}

func saltConfirmedPackageResult(value any, target, filename string) bool {
	text, ok := value.(string)
	return ok && (text == target || text == path.Join(target, filepath.Base(filename)))
}
