package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hiops/internal/agentproto"
	"hiops/internal/configcenter"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

const stackConfigSource = "stack-config"
const nativeStackConfigExecutor = "go-stack-config"
const stackConfigWorkFamily = store.LegacyTablePrefix + "stack_config_work"

type StackConfigOrigin struct {
	StackID, LogID, Command, ConfigID, GroupID, Host, Address, WorkPath, RunUser string
	Revision                                                                     int
	Size                                                                         int64
}

type stackConfigWork struct {
	Order                                                                 ModelFileOrder
	Lease, FileName, ConfigGroup, Port, Started, State, Message, Finished string
	Receipt                                                               *ModelFileReceipt
}

// A config command is a configuration ID and a relative destination below
// the registered work directory. Java String.split(" ") drops trailing spaces but does not
// collapse repeated spaces. Only an environment-relative path below the
// member work directory can identify a fixed file destination.
func stackConfigSelection(script, directory string) (id, target string, err error) {
	fields := strings.Split(strings.TrimRight(script, " "), " ")
	if len(fields) != 2 || !validCloudComputeID(fields[0]) || fields[0] == "." || fields[0] == ".." ||
		!fs.ValidPath(fields[1]) || strings.HasPrefix(fields[1], ".") || strings.ContainsRune(fields[1], '\\') || strings.ContainsFunc(fields[1], unicode.IsControl) {
		return "", "", modelError("配置操作须指定一个配置编号和一个目标文件名")
	}
	dir := strings.TrimRight(directory, "/")
	if dir == "" && strings.HasPrefix(directory, "/") {
		dir = "/"
	}
	if strings.HasPrefix(directory, "//") || dir != "/" && !agentproto.ValidOperationPath(dir) {
		return "", "", modelError("堆栈工作目录无效")
	}
	target = path.Join(dir, fields[1])
	if !agentproto.ValidOperationPath(target) {
		return "", "", modelError("配置文件目标路径无效")
	}
	return fields[0], target, nil
}

func stackConfigSealBinding(environment, app, logID string) string {
	return resourceNetworkID("stack-config-work-v1", environment, app, logID)
}

func (s service) saveStackConfigWork(ctx context.Context, tx *sql.Tx, work stackConfigWork) error {
	order := work.Order
	if order.StackConfig == nil || order.StackConfig.LogID == "" || order.App == "" || order.Environment == "" {
		return modelError("堆栈配置工作单归属无效")
	}
	id := order.StackConfig.LogID
	raw, err := json.Marshal(work)
	if err != nil {
		return err
	}
	key, err := objectstore.SelectWorkInputKey(ctx, tx, s.credentialKey)
	if err != nil {
		return err
	}
	sealed, err := key.Seal(stackConfigSealBinding(order.Environment, order.App, id), string(raw))
	if err != nil {
		return modelError("无法保护堆栈配置工作单")
	}
	return saveDocument(ctx, tx, stackConfigWorkFamily, id, document{"appId": order.App, "stackId": order.StackConfig.StackID, "state": work.State, "sealed": sealed})
}

func (s service) readStackConfigWork(ctx context.Context, tx *sql.Tx, env, app, id string) (stackConfigWork, error) {
	var work stackConfigWork
	row, err := findDocument(ctx, tx, stackConfigWorkFamily, id, "id", app, false)
	if err != nil {
		return work, err
	}
	raw, err := base64.StdEncoding.DecodeString(row.string("sealed"))
	if err != nil {
		return work, modelError("堆栈配置工作单无法读取")
	}
	clear, err := objectstore.OpenWorkInput(ctx, tx, s.credentialKey, stackConfigSealBinding(env, app, id), raw)
	if err != nil || json.Unmarshal([]byte(clear), &work) != nil || work.Order.StackConfig == nil || work.Order.StackConfig.LogID != id ||
		work.Order.App != app || work.Order.Environment != env || work.Order.StackConfig.StackID != row.string("stackId") || work.Lease == "" {
		return stackConfigWork{}, modelError("堆栈配置工作单身份不符")
	}
	return work, nil
}

func sameStackConfigOrder(a, b ModelFileOrder) bool {
	if a.StackConfig == nil || b.StackConfig == nil || !a.Deadline.Equal(b.Deadline) {
		return false
	}
	a.Deadline = b.Deadline
	return reflect.DeepEqual(a, b)
}

func stackConfigCurrent(ctx context.Context, tx *sql.Tx, order ModelFileOrder) (bool, error) {
	o := order.StackConfig
	if o == nil || o.StackID == "" || o.GroupID == "" || order.Action != StackStatusDeployPath || order.ModelJob != "" || order.ModelTask != "" ||
		len(order.Hosts) != 1 || order.Hosts[0] != o.Host || o.Address == "" || order.Nodes[o.Host].Address != o.Address {
		return false, nil
	}
	stack, err := findDocument(ctx, tx, stackDataFamily, o.StackID, "stackId", order.App, false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !stackConfigMemberMatches(stack, order) {
		return false, nil
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc g, `+store.LegacyTablePrefix+`config_file f
 JOIN `+store.LegacyTablePrefix+`config_revision r ON r.file_id=f.id AND r.revision=$5
 WHERE g.family=$1 AND g.id=$2 AND g.payload->>'appId'=$3 AND f.id=$4 AND f.appid=$3)`,
		stackGroupFamily, o.GroupID, order.App, o.ConfigID, o.Revision).Scan(&valid)
	return valid, err
}

func stackConfigMemberMatches(stack document, order ModelFileOrder) bool {
	o := order.StackConfig
	if o == nil || stack.string("stackId") != o.StackID {
		return false
	}
	cmd, err := selectStackCommand(stack, o.Command)
	if err != nil || cmd.string("type") != "config" || cmd.string("builtin") != "" || stack.string("hostName") != o.Host ||
		stack.string("hostIp") != o.Address || stack.string("groupId") != o.GroupID || stack.string("runUser") != o.RunUser || o.RunUser != "" && o.RunUser != order.User ||
		stack.string("workPath") != o.WorkPath || stack.string("stackConfigPendingId") != o.LogID {
		return false
	}
	source, target, err := stackConfigSelection(cmd.string("script"), o.WorkPath)
	if err != nil || source != o.ConfigID || target != order.Target {
		return false
	}
	return true
}

// The platform has already locked the node/target and rechecked its live
// policy. Try the shared catalog lock so opposing admission cannot deadlock.
func StackConfigClaimAllowed(ctx context.Context, tx *sql.Tx, order ModelFileOrder, host, target, credentialKey string) (bool, bool, error) {
	if order.StackConfig == nil || order.StackConfig.Host != host || target == "" || !time.Now().Before(order.Deadline) {
		return false, false, nil
	}
	var locked bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))").Scan(&locked); err != nil {
		return false, false, err
	}
	if !locked {
		return false, true, nil
	}
	s := service{credentialKey: credentialKey}
	w, err := s.readStackConfigWork(ctx, tx, order.Environment, order.App, order.StackConfig.LogID)
	var rejected modelError
	if errors.Is(err, sql.ErrNoRows) || errors.As(err, &rejected) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if w.State != "running" || w.Lease != target || !sameStackConfigOrder(w.Order, order) {
		return false, false, nil
	}
	ok, err := stackConfigCurrent(ctx, tx, order)
	return ok, false, err
}

type stackConfigVersion struct {
	name, group, digest string
	version             int
	size                int64
}

// The system configuration service stores each version as authenticated
// ciphertext. Freeze the selected revision before creating any node lease.
func (s service) stackConfigVersion(ctx context.Context, tx *sql.Tx, app, id string) (stackConfigVersion, error) {
	var v stackConfigVersion
	var encrypted []byte
	err := tx.QueryRowContext(ctx, `SELECT f.file_name,f.group_name,f.current_version,r.contents FROM `+store.LegacyTablePrefix+`config_file f
 JOIN `+store.LegacyTablePrefix+`config_revision r ON r.file_id=f.id AND r.revision=f.current_version WHERE f.appid=$1 AND f.id=$2 AND octet_length(r.contents)<=$3 FOR SHARE OF f,r`, app, id, configcenter.MaxAppConfigBytes+64).Scan(&v.name, &v.group, &v.version, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return v, modelError("当前应用的配置文件或修订不存在")
	}
	if err != nil {
		return v, err
	}
	body, err := objectstore.OpenCredential(s.credentialKey, "config/"+id, encrypted)
	if err != nil {
		return v, modelError("当前环境无法解开配置文件修订")
	}
	if len(body) > configcenter.MaxAppConfigBytes || v.version < 0 {
		return v, modelError("配置修订或正文长度无效")
	}
	sum := sha256.Sum256([]byte(body))
	v.digest = hex.EncodeToString(sum[:])
	v.size = int64(len(body))
	return v, nil
}

func (w stackConfigWork) log() document {
	o := w.Order.StackConfig
	row := document{"logId": o.LogID, "stackId": o.StackID, "appId": w.Order.App, "createBy": w.Order.Actor, "createDate": w.Started, "hostName": o.Host, "hostIp": o.Address, "port": w.Port,
		"exeType": o.Command, "execUser": w.Order.User, "pluginType": "go", "executor": nativeStackConfigExecutor, "operationType": "config", "status": w.State, "jid": w.Lease, "fileJobId": w.Order.ID, "timeOut": strconv.Itoa(w.Order.Timeout),
		"configurationId": o.ConfigID, "configurationVersion": o.Revision, "configurationTarget": w.Order.Target,
		"execBody": document{"confId": o.ConfigID, "groupName": w.ConfigGroup, "fileName": w.FileName, "currVersion": "V" + strconv.Itoa(o.Revision), "targetPath": w.Order.Target}}
	events := []document{{"time": w.Started, "type": "query", "text": "已读取本环境配置修订 V" + strconv.Itoa(o.Revision), "msg": "已读取本环境配置修订 V" + strconv.Itoa(o.Revision)},
		{"time": w.Started, "type": "sendFile", "text": "配置文件已登记，等候节点确认", "msg": "配置文件已登记，等候节点确认"}}
	row["lastUpdateTime"] = w.Started
	if w.Finished != "" {
		events = append(events, document{"time": w.Finished, "type": "checkJid", "text": w.Message, "msg": w.Message})
		row["lastUpdateTime"], row["endDate"] = w.Finished, w.Finished
	}
	row["execResult"] = events
	if w.Receipt != nil {
		row["sha256"], row["fileMode"], row["ownerPrimaryGroup"] = w.Receipt.SHA256, w.Receipt.Mode, w.Receipt.OwnerPrimaryGroup
	}
	return row
}
