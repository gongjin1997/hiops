package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// HostAggregationControlSchema registers control-plane schema extensions for unified
// host identity, 1:1 Go node linking, and host-scoped resource requests (方案 6.1).
const HostAggregationControlSchema = `
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS host_asset_id text NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS retired_at timestamptz;
CREATE INDEX IF NOT EXISTS nodes_project_host_asset ON nodes(project_id, host_asset_id) WHERE host_asset_id <> '';
ALTER TABLE inventory_requests DROP CONSTRAINT IF EXISTS inventory_requests_project_id_asset_id_fkey;
ALTER TABLE inventory_requests ADD COLUMN IF NOT EXISTS asset_name text NOT NULL DEFAULT '';
`

// HostAggregationEnvSchema drops the obsolete master-data-to-CMDB push queue (方案 6.13, P4-04).
const HostAggregationEnvSchema = `
DROP TABLE IF EXISTS legacy_cmdb_push;
`

func hostRevision(host catalog.Doc) int {
	rev := int(catalog.HostInt64(host["revision"]))
	if rev < 1 {
		return 1
	}
	return rev
}

// SyncHostAgentChannelTx records the 1:1 Go Agent channel association on a CMDB host
// document and persists it in the active environment transaction.
func SyncHostAgentChannelTx(ctx context.Context, envTx *sql.Tx, app, hostID, nodeID, nodeEnv, actor string) error {
	if envTx == nil || hostID == "" || nodeID == "" {
		return nil
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		catalog.HostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host catalog.Doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	host["go_node_id"] = nodeID
	if nodeEnv != "" {
		host["go_node_environment"] = nodeEnv
	}
	host["channel_type"] = catalog.ComputeHostChannelType(host)
	if host.Str("lifecycle_status") == "" {
		host["lifecycle_status"] = catalog.HostLifecycleActive
	}
	if actor != "" {
		catalog.AssetChanges(host, actor, false)
	}
	return catalog.Persist(ctx, envTx, catalog.HostKind, host, true)
}

func updateSaltPip(host catalog.Doc, masterID int64, remove bool) {
	master := strconv.FormatInt(masterID, 10)
	var parts []string
	seen := map[string]bool{}
	for raw := range strings.SplitSeq(host.Str("pip"), ",") {
		item := strings.TrimSpace(raw)
		if item == "" || seen[item] || remove && item == master {
			continue
		}
		seen[item] = true
		parts = append(parts, item)
	}
	if !remove && !seen[master] {
		parts = append(parts, master)
	}
	if len(parts) > 0 {
		host["pip"] = strings.Join(parts, ",")
	} else {
		delete(host, "pip")
	}
}

// SyncHostSaltChannelTx updates a CMDB host document's Salt execution channel fields
// when a Salt Minion binding is written (masterID > 0) or removed (masterID == 0).
// When binding, it also ensures masterID is present in payload.pip while preserving
// any existing comma-separated master IDs.
func SyncHostSaltChannelTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, minionID, actor string) error {
	return updateHostSaltTx(ctx, envTx, app, hostID, masterID, minionID, actor, false)
}

// ClearDeletedSaltMasterTx prunes a deleted master without disturbing another binding.
func ClearDeletedSaltMasterTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, actor string) error {
	return updateHostSaltTx(ctx, envTx, app, hostID, masterID, "", actor, true)
}

func updateHostSaltTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, minionID, actor string, deleted bool) error {
	if envTx == nil || hostID == "" {
		return nil
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		catalog.HostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host catalog.Doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	if deleted {
		updateSaltPip(host, masterID, true)
		if catalog.HostInt64(host["salt_master_id"]) == masterID {
			delete(host, "salt_master_id")
			delete(host, "salt_minion_id")
		}
	} else if masterID > 0 && strings.TrimSpace(minionID) != "" {
		host["salt_master_id"] = masterID
		host["salt_minion_id"] = strings.TrimSpace(minionID)
		updateSaltPip(host, masterID, false)
	} else {
		delete(host, "salt_master_id")
		delete(host, "salt_minion_id")
	}
	host["channel_type"] = catalog.ComputeHostChannelType(host)
	if host.Str("lifecycle_status") == "" {
		host["lifecycle_status"] = catalog.HostLifecycleActive
	}
	if actor != "" {
		catalog.AssetChanges(host, actor, false)
	}
	return catalog.Persist(ctx, envTx, catalog.HostKind, host, true)
}

// CheckHostRetirableTx enforces 方案 6.1 retirement guards: a host with pending or
// assigned resource requests or in-flight release/ops/salt/node tasks cannot be retired.
func CheckHostRetirableTx(ctx context.Context, controlQ, envQ catalog.Reader, project, app string, host catalog.Doc) (string, error) {
	return hostBusyReason(ctx, controlQ, envQ, project, app, host, "退役")
}

// hostBusyReason returns why the host cannot be retired or deleted right now;
// verb names the refused action in the message (退役 or 删除).
func hostBusyReason(ctx context.Context, controlQ, envQ catalog.Reader, project, app string, host catalog.Doc, verb string) (string, error) {
	if host == nil {
		return "", catalog.Invalid("主机资产不存在")
	}
	hostID := host.Str("id")
	nativeAssetID := host.Str("native_asset_id")
	hostName := host.Str("host_name")
	hostIP := host.Str("host_innerip")
	nodeID := host.Str("go_node_id")

	assetIDs := []string{hostID}
	if nativeAssetID != "" && nativeAssetID != hostID {
		assetIDs = append(assetIDs, nativeAssetID)
	}

	// 1. Check pending or assigned resource requests in control DB.
	var hasReq bool
	if err := controlQ.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM approval_resource_requests
		WHERE project_id=$1 AND asset_id=ANY($2::text[]) AND state IN ('requested','assigned')
	)`, project, pq.Array(assetIDs)).Scan(&hasReq); err != nil {
		return "", err
	}
	if hasReq {
		return "主机仍有未结或已分配的资源申请，无法" + verb, nil
	}

	// Collect all matching Go node IDs (linked by go_node_id, host_asset_id, or exact name+address).
	nodeIDs := []string{}
	seenNode := map[string]bool{}
	if nodeID != "" {
		nodeIDs = append(nodeIDs, nodeID)
		seenNode[nodeID] = true
	}
	rows, err := controlQ.QueryContext(ctx, `SELECT id FROM node_agents
		WHERE project_id=$1 AND (
			host_asset_id=$2
			OR ($3<>'' AND name=$3 AND ($4='' OR address=$4))
		)`, project, hostID, hostName, hostIP)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var nid string
		if err = rows.Scan(&nid); err != nil {
			rows.Close()
			return "", err
		}
		if nid != "" && !seenNode[nid] {
			seenNode[nid] = true
			nodeIDs = append(nodeIDs, nid)
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	if err = rows.Close(); err != nil {
		return "", err
	}

	// 2. Check in-flight release tasks and node lifecycle/install tasks in control DB.
	if len(nodeIDs) > 0 {
		var busyControl bool
		err := controlQ.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM release_tasks WHERE node_id=ANY($1::text[]) AND status IN ('queued','running'))
			OR EXISTS(SELECT 1 FROM node_service_operations WHERE node_id=ANY($1::text[]) AND status IN ('queued','leased'))
			OR EXISTS(SELECT 1 FROM node_agent_installs WHERE node_id=ANY($1::text[]) AND status IN ('queued','leased'))`, pq.Array(nodeIDs)).Scan(&busyControl)
		if err != nil {
			return "", err
		}
		if busyControl {
			return "主机仍有在途发布任务或节点操作，无法" + verb, nil
		}
	}

	// 3. Check in-flight basic ops jobs and Salt jobs in env DB.
	if envQ != nil {
		basicTable := "ops_basic_targets"
		if catalog.TableExistsIn(ctx, envQ, basicTable) {
			var busyBasic bool
			err := envQ.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM `+basicTable+`
				WHERE status IN ('queued','running')
				  AND (
					(coalesce(cardinality($1::text[]),0)>0 AND node_id=ANY($1::text[]))
					OR ($2<>'' AND node_name=$2 AND ($3='' OR address=$3))
				  )
			)`, pq.Array(nodeIDs), hostName, hostIP).Scan(&busyBasic)
			if err != nil {
				return "", err
			}
			if busyBasic {
				return "主机仍有在途运维作业，无法" + verb, nil
			}
		}
		for _, saltCheck := range []struct {
			table  string
			states []string
		}{
			{"node_salt_op_targets", []string{"ready", "submitting", "accepted"}},
			{"node_salt_file_targets", []string{"ready", "submitting", "accepted", "checking"}},
		} {
			if !catalog.TableExistsIn(ctx, envQ, saltCheck.table) {
				continue
			}
			var busySalt bool
			err := envQ.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM `+saltCheck.table+`
				WHERE state=ANY($1::text[]) AND (asset_id=$2 OR ($3<>'' AND host_name=$3))
			)`, pq.Array(saltCheck.states), hostID, hostName).Scan(&busySalt)
			if err != nil {
				return "", err
			}
			if busySalt {
				return "主机仍有在途 Salt 作业，无法" + verb, nil
			}
		}
	}
	return "", nil
}

// TransitionHostLifecycleTx transitions a CMDB host asset's lifecycle state and enforces
// retirement guards & cross-table synchronization with nodes and legacy inventory_assets.
func TransitionHostLifecycleTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor, hostID, nextStatus, reason string) (catalog.Doc, error) {
	return transitionHostLifecycle(ctx, controlTx, envTx, project, app, actor, hostID, nextStatus, reason, 0)
}

func recordLifecycle(ctx context.Context, tx *sql.Tx, project, actor, hostID, action, from, to, reason string, revision int) error {
	return audit.RecordEnv(ctx, tx, audit.Event{ProjectID: project, ActorID: actor, Action: action,
		ResourceType: audit.InferResourceType(action), ResourceID: hostID, Outcome: "success",
		Detail: map[string]any{"reason": strings.TrimSpace(reason), "revision": revision, "from": from, "to": to}})
}

func transitionHostLifecycle(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor, hostID, nextStatus, reason string, expected int) (catalog.Doc, error) {
	status := catalog.NormalizeHostLifecycle(nextStatus)
	if status == "" {
		return nil, &httpx.ReleaseError{Status: 422, Message: "无效的主机生命周期状态，可选 planned、active、maintenance 或 retired"}
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		catalog.HostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &httpx.ReleaseError{Status: 404, Message: "主机资产不存在"}
	}
	if err != nil {
		return nil, err
	}
	var host catalog.Doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return nil, err
	}
	if expected != 0 && hostRevision(host) != expected {
		return nil, httpx.ReleaseConflict("主机修订已变化，请刷新后重试")
	}
	current := catalog.NormalizeHostLifecycle(host.Str("lifecycle_status"))
	if catalog.IsHostDocRetired(host) {
		if status == catalog.HostLifecycleRetired {
			// A-04: the host and its channels live in two databases that commit one
			// after the other. Retiring an already retired host again finishes the
			// channel part if an earlier attempt stopped half way.
			return host, retireHostChannelsTx(ctx, controlTx, project, hostID, host)
		}
		return unretireHostTx(ctx, controlTx, envTx, project, app, actor, hostID, host, status, reason)
	}
	if status == catalog.HostLifecycleRetired {
		reason = strings.TrimSpace(reason)
		if !httpx.ChangeReason(reason) {
			return nil, &httpx.ReleaseError{Status: 422, Message: "退役原因不能超过 2400 字节，也不能含空字符"}
		}
		blockReason, err := CheckHostRetirableTx(ctx, controlTx, envTx, project, app, host)
		if err != nil {
			return nil, err
		}
		if blockReason != "" {
			return nil, httpx.ReleaseConflict(blockReason)
		}
		now := time.Now().UTC()
		host["lifecycle_status"] = catalog.HostLifecycleRetired
		host["retired_at"] = now.Format(time.RFC3339)
		host["retired_by"] = actor
		host["retire_reason"] = reason
		host["revision"] = hostRevision(host) + 1
		catalog.AssetChanges(host, actor, false)
		if err = catalog.Persist(ctx, envTx, catalog.HostKind, host, true); err != nil {
			return nil, err
		}
		if err = retireHostChannelsTx(ctx, controlTx, project, hostID, host); err != nil {
			return nil, err
		}
		if err = recordLifecycle(ctx, controlTx, project, actor, hostID, "cmdb.host.retire", current, status, reason, hostRevision(host)); err != nil {
			return nil, err
		}
		return host, nil
	}
	if current == status {
		return host, nil
	}
	host["lifecycle_status"] = status
	host["revision"] = hostRevision(host) + 1
	catalog.AssetChanges(host, actor, false)
	if err = catalog.Persist(ctx, envTx, catalog.HostKind, host, true); err != nil {
		return nil, err
	}
	if err = recordLifecycle(ctx, controlTx, project, actor, hostID, "cmdb.host.lifecycle."+status, current, status, reason, hostRevision(host)); err != nil {
		return nil, err
	}
	return host, nil
}

// unretireHostTx brings a retired host back to status (A-01). It is refused while
// another host in use already has the same name or address; the linked node and
// inventory asset are brought back with it.
func unretireHostTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor, hostID string, host catalog.Doc, status, reason string) (catalog.Doc, error) {
	other, err := FindHostMatch(ctx, envTx, app, host.Str("host_name"), host.Str("host_innerip"))
	if err != nil {
		return nil, err
	}
	if other != nil && other.Str("id") != hostID {
		return nil, httpx.ReleaseConflict("已有同名或同地址的在用主机，不能恢复这台退役主机")
	}
	host["lifecycle_status"] = status
	delete(host, "retired_at")
	delete(host, "retired_by")
	delete(host, "retire_reason")
	host["revision"] = hostRevision(host) + 1
	catalog.AssetChanges(host, actor, false)
	if err = catalog.Persist(ctx, envTx, catalog.HostKind, host, true); err != nil {
		return nil, err
	}
	nodeID := host.Str("go_node_id")
	// Match the nodes the same way retireHostChannelsTx does. A node found only by
	// name and address would otherwise stay retired and keep the host shown as retired.
	if _, err = controlTx.ExecContext(ctx, `UPDATE node_agents SET retired_at=NULL
		WHERE project_id=$1 AND retired_at IS NOT NULL AND (
			($2<>'' AND id=$2)
			OR host_asset_id=$3
			OR ($4<>'' AND name=$4 AND ($5='' OR address=$5))
		)`, project, nodeID, hostID, host.Str("host_name"), host.Str("host_innerip")); err != nil {
		return nil, err
	}
	if _, err = controlTx.ExecContext(ctx, `UPDATE cmdb_inventory_assets SET retired_at=NULL, revision=revision+1
		WHERE project_id=$1 AND retired_at IS NOT NULL AND (id=$2 OR ($3<>'' AND id=$3) OR ($4<>'' AND node_id=$4))`,
		project, hostID, host.Str("native_asset_id"), nodeID); err != nil {
		return nil, err
	}
	if err = recordLifecycle(ctx, controlTx, project, actor, hostID, "cmdb.host.unretire", catalog.HostLifecycleRetired, status, reason, hostRevision(host)); err != nil {
		return nil, err
	}
	return host, nil
}

// retireHostChannelsTx marks the host's Go Agent nodes retired, so releases,
// execution and enrollment block them at once, and keeps a mirrored legacy
// inventory row in step. Retiring and deleting a host both use it.
func retireHostChannelsTx(ctx context.Context, controlTx *sql.Tx, project, hostID string, host catalog.Doc) error {
	nodeID := host.Str("go_node_id")
	hostName, hostIP := host.Str("host_name"), host.Str("host_innerip")
	if _, err := controlTx.ExecContext(ctx, `UPDATE node_agents SET retired_at=COALESCE(retired_at, now())
			WHERE project_id=$1 AND (
				($2<>'' AND id=$2)
				OR host_asset_id=$3
				OR ($4<>'' AND name=$4 AND ($5='' OR address=$5))
			)`, project, nodeID, hostID, hostName, hostIP); err != nil {
		return err
	}
	_, err := controlTx.ExecContext(ctx, `UPDATE cmdb_inventory_assets SET retired_at=COALESCE(retired_at, now()), revision=revision+1
			WHERE project_id=$1 AND retired_at IS NULL AND (
				id=$2 OR ($3<>'' AND id=$3) OR ($4<>'' AND node_id=$4)
			)`, project, hostID, host.Str("native_asset_id"), nodeID)
	return err
}

// BackfillHostExecutionChannelsTx backfills 1:1 Go Agent node links and Salt Minion
// channel fields onto CMDB host assets and sets nodes.host_asset_id (方案 6.1).
func BackfillHostExecutionChannelsTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor string) (linkedGo int, linkedSalt int, err error) {
	if actor == "" {
		actor = "system-migration"
	}
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	hosts, err := catalog.Many(ctx, envTx, p, "seq", catalog.SearchLimit, 0)
	if err != nil {
		return 0, 0, err
	}
	byID := make(map[string]catalog.Doc, len(hosts))
	byNodeID := make(map[string]catalog.Doc, len(hosts))
	byNameIP := make(map[[2]string][]catalog.Doc, len(hosts))
	byName := make(map[string][]catalog.Doc, len(hosts))
	dirty := make(map[string]bool, len(hosts))

	registerHost := func(h catalog.Doc) {
		id := h.Str("id")
		byID[id] = h
		if nid := h.Str("go_node_id"); nid != "" {
			byNodeID[nid] = h
		}
		key := [2]string{strings.ToLower(h.Str("host_name")), strings.TrimSpace(h.Str("host_innerip"))}
		byNameIP[key] = append(byNameIP[key], h)
		byName[strings.ToLower(h.Str("host_name"))] = append(byName[strings.ToLower(h.Str("host_name"))], h)
	}
	for _, h := range hosts {
		if h.Str("lifecycle_status") == "" {
			h["lifecycle_status"] = catalog.HostLifecycleActive
			dirty[h.Str("id")] = true
		}
		registerHost(h)
	}

	// Load latest enrollment asset binding per node_id.
	enrollAssetByNode := map[string]string{}
	if catalog.TableExistsIn(ctx, controlTx, "node_enrollments") {
		rows, err := controlTx.QueryContext(ctx, `SELECT DISTINCT ON (node_id) node_id, cmdb_asset
			FROM node_enrollments
			WHERE project_id=$1 AND cmdb_asset<>''
			ORDER BY node_id, created_at DESC, id DESC`, project)
		if err != nil {
			return 0, 0, err
		}
		for rows.Next() {
			var nid, aid string
			if err = rows.Scan(&nid, &aid); err != nil {
				rows.Close()
				return 0, 0, err
			}
			enrollAssetByNode[nid] = aid
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return 0, 0, err
		}
		rows.Close()
	}

	// 1. Link Go Agent nodes 1:1 with CMDB host assets.
	nodeRows, err := controlTx.QueryContext(ctx, `SELECT id, name, coalesce(address,''), environment, coalesce(host_asset_id,''), retired_at
		FROM node_agents WHERE project_id=$1 ORDER BY id`, project)
	if err != nil {
		return 0, 0, err
	}
	type nodeRec struct {
		id, name, address, env, hostAssetID string
		retiredAt                           sql.NullTime
	}
	var allNodes []nodeRec
	for nodeRows.Next() {
		var nr nodeRec
		if err = nodeRows.Scan(&nr.id, &nr.name, &nr.address, &nr.env, &nr.hostAssetID, &nr.retiredAt); err != nil {
			nodeRows.Close()
			return 0, 0, err
		}
		allNodes = append(allNodes, nr)
	}
	if err = nodeRows.Err(); err != nil {
		nodeRows.Close()
		return 0, 0, err
	}
	nodeRows.Close()

	for _, nr := range allNodes {
		var host catalog.Doc
		if nr.hostAssetID != "" {
			host = byID[nr.hostAssetID]
		}
		if host == nil {
			if aid := enrollAssetByNode[nr.id]; aid != "" {
				host = byID[aid]
			}
		}
		if host == nil {
			host = byNodeID[nr.id]
		}
		if host == nil && nr.name != "" && nr.address != "" {
			if list := byNameIP[[2]string{strings.ToLower(nr.name), strings.TrimSpace(nr.address)}]; len(list) == 1 {
				host = list[0]
			}
		}
		if host == nil && nr.name != "" && nr.address == "" {
			if list := byName[strings.ToLower(nr.name)]; len(list) == 1 {
				host = list[0]
			}
		}
		if host == nil {
			continue
		}
		hostID := host.Str("id")
		if host.Str("go_node_id") != nr.id || host.Str("go_node_environment") != nr.env {
			host["go_node_id"] = nr.id
			host["go_node_environment"] = nr.env
			host["channel_type"] = catalog.ComputeHostChannelType(host)
			dirty[hostID] = true
			linkedGo++
		}
		if nr.retiredAt.Valid && !catalog.IsHostDocRetired(host) {
			host["lifecycle_status"] = catalog.HostLifecycleRetired
			host["retired_at"] = nr.retiredAt.Time.UTC().Format(time.RFC3339)
			dirty[hostID] = true
		} else if catalog.IsHostDocRetired(host) && !nr.retiredAt.Valid {
			if _, err = controlTx.ExecContext(ctx, `UPDATE node_agents SET retired_at=now() WHERE id=$1`, nr.id); err != nil {
				return 0, 0, err
			}
		}
		if nr.hostAssetID != hostID {
			if _, err = controlTx.ExecContext(ctx, `UPDATE node_agents SET host_asset_id=$2 WHERE id=$1`, nr.id, hostID); err != nil {
				return 0, 0, err
			}
		}
	}

	// 2. Write Salt minion bindings onto CMDB host execution channel fields.
	saltTable := "node_salt_minion_bindings"
	if catalog.TableExistsIn(ctx, envTx, saltTable) {
		sRows, err := envTx.QueryContext(ctx, `SELECT asset_id, master_id, minion_id FROM `+saltTable+` WHERE app_id=$1 ORDER BY asset_id`, app)
		if err != nil {
			return 0, 0, err
		}
		type saltRec struct {
			assetID  string
			masterID int64
			minionID string
		}
		var bindings []saltRec
		for sRows.Next() {
			var sr saltRec
			if err = sRows.Scan(&sr.assetID, &sr.masterID, &sr.minionID); err != nil {
				sRows.Close()
				return 0, 0, err
			}
			bindings = append(bindings, sr)
		}
		if err = sRows.Err(); err != nil {
			sRows.Close()
			return 0, 0, err
		}
		sRows.Close()
		for _, sr := range bindings {
			host := byID[sr.assetID]
			if host == nil {
				continue
			}
			if catalog.HostInt64(host["salt_master_id"]) != sr.masterID || host.Str("salt_minion_id") != sr.minionID {
				host["salt_master_id"] = sr.masterID
				host["salt_minion_id"] = sr.minionID
				host["channel_type"] = catalog.ComputeHostChannelType(host)
				dirty[host.Str("id")] = true
				linkedSalt++
			}
		}
	}

	// Ensure every host has normalized channel_type and persist modified rows.
	for _, h := range hosts {
		wantCh := catalog.ComputeHostChannelType(h)
		if h.Str("channel_type") != wantCh {
			h["channel_type"] = wantCh
			dirty[h.Str("id")] = true
		}
		if dirty[h.Str("id")] {
			catalog.AssetChanges(h, actor, false)
			if err = catalog.Persist(ctx, envTx, catalog.HostKind, h, true); err != nil {
				return 0, 0, err
			}
		}
	}
	return linkedGo, linkedSalt, nil
}

// NativeInventoryMigrationReport summarizes migrating native inventory governance tables
// into the unified CMDB host/instance model, master data, and audit log (方案 6.1, 6.13).
type NativeInventoryMigrationReport struct {
	ProjectID          string   `json:"projectId"`
	AppID              string   `json:"appId"`
	MigratedModels     int      `json:"migratedModels"`
	MigratedColumns    int      `json:"migratedColumns"`
	MigratedBizNodes   int      `json:"migratedBizNodes"`
	MigratedResNodes   int      `json:"migratedResNodes"`
	MigratedHostAssets int      `json:"migratedHostAssets"`
	MigratedInstances  int      `json:"migratedInstances"`
	MigratedHistories  int      `json:"migratedHistories"`
	LinkedGoNodes      int      `json:"linkedGoNodes"`
	LinkedSaltBindings int      `json:"linkedSaltBindings"`
	Warnings           []string `json:"warnings,omitempty"`
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9_]+`)

func nativeModelUniqueID(modelID string) string {
	clean := nonSlugChars.ReplaceAllString(strings.ToLower(strings.TrimSpace(modelID)), "_")
	clean = strings.Trim(clean, "_")
	if clean == "" {
		clean = "model"
	}
	uid := "inv_" + clean
	if len(uid) > 32 {
		uid = uid[:32]
	}
	return uid
}

func isHostLikeNativeModel(modelID, modelName string) bool {
	lowerID := strings.ToLower(strings.TrimSpace(modelID))
	lowerName := strings.ToLower(strings.TrimSpace(modelName))
	return lowerID == "m_host" || lowerID == "host" || strings.Contains(lowerID, "host") ||
		strings.Contains(lowerName, "主机") || strings.Contains(lowerName, "host") || strings.Contains(lowerName, "server")
}

// MigrateNativeInventoryToCMDBTx idempotently migrates native inventory governance data
// (inventory_models, inventory_groups, inventory_assets, inventory_history) into CMDB
// models/columns/instances/business topology, master data resource groups, and audit_events,
// and backfills 1:1 Go node & Salt execution channel links (方案 6.1).
func MigrateNativeInventoryToCMDBTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor string) (*NativeInventoryMigrationReport, error) {
	if actor == "" {
		actor = "system-migration"
	}
	if app == "" {
		app = project
	}
	report := &NativeInventoryMigrationReport{ProjectID: project, AppID: app}
	now := catalog.Stamp()

	// 1. Migrate inventory_models -> CMDB models + modelcolumns (preserving required + type).
	modelUniqueByNativeID := map[string]string{}
	modelNameByNativeID := map[string]string{}
	mRows, err := controlTx.QueryContext(ctx, `SELECT id, name, fields FROM cmdb_inventory_models WHERE project_id=$1 ORDER BY id`, project)
	if err != nil {
		return nil, err
	}
	type nativeModelRow struct {
		id, name string
		fields   []catalog.InvField
	}
	var nativeModels []nativeModelRow
	for mRows.Next() {
		var mr nativeModelRow
		var rawFields []byte
		if err = mRows.Scan(&mr.id, &mr.name, &rawFields); err != nil {
			mRows.Close()
			return nil, err
		}
		_ = json.Unmarshal(rawFields, &mr.fields)
		nativeModels = append(nativeModels, mr)
	}
	if err = mRows.Err(); err != nil {
		mRows.Close()
		return nil, err
	}
	mRows.Close()

	for _, mr := range nativeModels {
		modelNameByNativeID[mr.id] = mr.name
		uid := nativeModelUniqueID(mr.id)
		modelUniqueByNativeID[mr.id] = uid

		p := catalog.Where(catalog.ModelsKind)
		p.Match("appid", app)
		p.Match("uniqueId", uid)
		existing, err := catalog.First(ctx, envTx, p)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			modelDoc := catalog.Doc{
				"id":              catalog.NewID(false),
				"uniqueId":        uid,
				"modelName":       mr.name,
				"appid":           app,
				"type":            1,
				"modelGroup":      "t_default",
				"scope":           1,
				"native_model":    true,
				"native_model_id": mr.id,
				"createdBy":       actor,
				"lastUpdatedBy":   actor,
				"createdDate":     now,
				"lastUpdatedDate": now,
			}
			if err = catalog.Persist(ctx, envTx, catalog.ModelsKind, modelDoc, true); err != nil {
				return nil, err
			}
			report.MigratedModels++
		}
		for idx, f := range mr.fields {
			ft := 0
			switch f.Type {
			case "number":
				ft = 3
			case "boolean":
				ft = 4
			default:
				ft = 0
			}
			cp := catalog.Where(catalog.ColumnsKind)
			cp.Match("appid", app)
			cp.Match("uniqueId", uid)
			cp.Match("propertyId", f.Key)
			existingCol, err := catalog.First(ctx, envTx, cp)
			if err != nil {
				return nil, err
			}
			if existingCol == nil {
				colDoc := catalog.Doc{
					"id":              catalog.NewID(false),
					"uniqueId":        uid,
					"propertyId":      f.Key,
					"propertyName":    f.Key,
					"fieldType":       ft,
					"valueType":       f.Type,
					"required":        f.Required,
					"readonly":        false,
					"display":         true,
					"appid":           app,
					"type":            1,
					"source":          "0",
					"order":           idx + 1,
					"createdBy":       actor,
					"lastUpdatedBy":   actor,
					"createdDate":     now,
					"lastUpdatedDate": now,
				}
				if err = catalog.Persist(ctx, envTx, catalog.ColumnsKind, colDoc, true); err != nil {
					return nil, err
				}
				report.MigratedColumns++
			}
		}
	}

	// 2. Migrate inventory_groups -> CMDB business topology & master data resource groups.
	gRows, err := controlTx.QueryContext(ctx, `SELECT id, tree, coalesce(parent_id,''), name, revision FROM cmdb_inventory_groups WHERE project_id=$1 ORDER BY id`, project)
	if err != nil {
		return nil, err
	}
	type nativeGroupRow struct {
		id, tree, parentID, name string
		revision                 int
	}
	var nativeGroups []nativeGroupRow
	for gRows.Next() {
		var gr nativeGroupRow
		if err = gRows.Scan(&gr.id, &gr.tree, &gr.parentID, &gr.name, &gr.revision); err != nil {
			gRows.Close()
			return nil, err
		}
		nativeGroups = append(nativeGroups, gr)
	}
	if err = gRows.Err(); err != nil {
		gRows.Close()
		return nil, err
	}
	gRows.Close()

	groupByID := make(map[string]nativeGroupRow, len(nativeGroups))
	for _, g := range nativeGroups {
		groupByID[g.id] = g
	}
	groupDepth := func(id string) int {
		d := 0
		seen := map[string]bool{}
		cur := id
		for cur != "" && !seen[cur] {
			seen[cur] = true
			g, ok := groupByID[cur]
			if !ok || g.parentID == "" {
				break
			}
			d++
			cur = g.parentID
		}
		return d
	}
	sort.SliceStable(nativeGroups, func(i, j int) bool {
		di, dj := groupDepth(nativeGroups[i].id), groupDepth(nativeGroups[j].id)
		if di != dj {
			return di < dj
		}
		return nativeGroups[i].id < nativeGroups[j].id
	})

	for _, g := range nativeGroups {
		depth := groupDepth(g.id)
		if g.tree == "business" {
			bizModel := "m_biz"
			if depth == 1 {
				bizModel = "m_set"
			} else if depth >= 2 {
				bizModel = "m_module"
			}
			bp := catalog.Where(catalog.InstanceKind(bizModel))
			bp.Match("appid", app)
			bp.Match("inst_id", g.id)
			existing, err := catalog.First(ctx, envTx, bp)
			if err != nil {
				return nil, err
			}
			if existing == nil {
				nodeDoc := catalog.Doc{
					"id":                g.id,
					"inst_id":           g.id,
					"model_id":          bizModel,
					"obj_id":            bizModel,
					"inst_name":         catalog.BuiltinInstanceNames[bizModel],
					"obj_name":          g.name,
					"account_id":        g.id,
					"appid":             app,
					"native_group_id":   g.id,
					"revision":          g.revision,
					"created_by":        actor,
					"last_updated_by":   actor,
					"created_date":      now,
					"last_updated_date": now,
				}
				if g.parentID != "" {
					nodeDoc["belong"] = g.parentID
					if parent, ok := groupByID[g.parentID]; ok {
						nodeDoc["belong_name"] = parent.name
					}
				}
				if err = catalog.Persist(ctx, envTx, catalog.InstanceKind(bizModel), nodeDoc, true); err != nil {
					return nil, err
				}
				report.MigratedBizNodes++
			}
			if depth == 0 {
				cp := catalog.Where(catalog.BizCatalog)
				cp.Match("appid", app)
				cp.Match("instId", g.id)
				if ex, err := catalog.First(ctx, envTx, cp); err == nil && ex == nil {
					_ = catalog.Persist(ctx, envTx, catalog.BizCatalog, catalog.Doc{
						"id":              catalog.NewID(true),
						"instId":          g.id,
						"instName":        g.name,
						"objId":           "m_biz",
						"objName":         g.name,
						"appid":           app,
						"type":            1,
						"groupType":       1,
						"createdBy":       actor,
						"createdDate":     now,
						"lastUpdatedBy":   actor,
						"lastUpdatedDate": now,
					}, true)
				}
			}
		} else if g.tree == "resource" && catalog.MasterDataTableExists(ctx, envTx) {
			sourceType := "enterprise"
			parentID := "default"
			grandID := ""
			if depth == 1 {
				sourceType = "region"
				parentID = g.parentID
				grandID = "default"
			} else if depth >= 2 {
				sourceType = "security_domain"
				parentID = g.parentID
				if p, ok := groupByID[g.parentID]; ok {
					grandID = p.parentID
				}
			}
			var exists bool
			if err = envTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM config_master_data WHERE id=$1)`, g.id).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				metaDoc := catalog.Doc{
					"sourceId":         g.id,
					"sourceName":       g.name,
					"appId":            app,
					"sourceType":       sourceType,
					"isUsed":           "yes",
					"isShare":          "no",
					"sourceParentId":   parentID,
					"sourceParentCode": "",
					"sourceGrandId":    grandID,
					"sourceGrandCode":  "",
					"sourceObj":        catalog.Doc{"data": g.id, "nativeGroupId": g.id},
					"type":             "0",
					"createBy":         actor,
					"createDate":       now,
					"lastUpdateBy":     actor,
					"lastUpdateDate":   now,
				}
				raw, err := json.Marshal(metaDoc)
				if err != nil {
					return nil, err
				}
				if _, err = envTx.ExecContext(ctx, `INSERT INTO config_master_data(id,payload) VALUES($1,$2::jsonb) ON CONFLICT (id) DO NOTHING`, g.id, string(raw)); err != nil {
					return nil, err
				}
				report.MigratedResNodes++
			}
		}
	}

	// 3. Migrate inventory_assets -> CMDB host assets (cmdb_host_t) or model instances (cmdb_<model>_t).
	aRows, err := controlTx.QueryContext(ctx, `SELECT a.id, a.model_id, a.name, a.external_key, a.environment,
		a.business_group, a.resource_group, coalesce(a.node_id,''), a.attrs, a.revision, a.retired_at,
		coalesce(n.name,''), coalesce(n.address,''), coalesce(n.environment,'')
		FROM cmdb_inventory_assets a
		LEFT JOIN node_agents n ON (n.project_id, n.id) = (a.project_id, a.node_id)
		WHERE a.project_id=$1 ORDER BY a.id`, project)
	if err != nil {
		return nil, err
	}
	type nativeAssetRow struct {
		id, modelID, name, extKey, env, bizGroup, resGroup, nodeID string
		attrs                                                      map[string]any
		revision                                                   int
		retiredAt                                                  sql.NullTime
		nodeName, nodeAddress, nodeEnv                             string
	}
	var nativeAssets []nativeAssetRow
	for aRows.Next() {
		var ar nativeAssetRow
		var rawAttrs []byte
		if err = aRows.Scan(&ar.id, &ar.modelID, &ar.name, &ar.extKey, &ar.env,
			&ar.bizGroup, &ar.resGroup, &ar.nodeID, &rawAttrs, &ar.revision, &ar.retiredAt,
			&ar.nodeName, &ar.nodeAddress, &ar.nodeEnv); err != nil {
			aRows.Close()
			return nil, err
		}
		_ = json.Unmarshal(rawAttrs, &ar.attrs)
		if ar.attrs == nil {
			ar.attrs = map[string]any{}
		}
		nativeAssets = append(nativeAssets, ar)
	}
	if err = aRows.Err(); err != nil {
		aRows.Close()
		return nil, err
	}
	aRows.Close()

	for _, ar := range nativeAssets {
		// Always backfill asset_name onto inventory_requests so Approval Center shows readable names.
		if _, err = controlTx.ExecContext(ctx, `UPDATE approval_resource_requests SET asset_name=$3 WHERE project_id=$1 AND asset_id=$2 AND asset_name=''`, project, ar.id, ar.name); err != nil {
			return nil, err
		}

		lifecycle := catalog.HostLifecycleActive
		retiredAtStr := ""
		if ar.retiredAt.Valid {
			lifecycle = catalog.HostLifecycleRetired
			retiredAtStr = ar.retiredAt.Time.UTC().Format(time.RFC3339)
		}

		attrIP := strings.TrimSpace(catalog.JavaValue(ar.attrs["host_innerip"]))
		if attrIP == "" {
			attrIP = strings.TrimSpace(catalog.JavaValue(ar.attrs["ip"]))
		}
		isHost := ar.nodeID != "" || attrIP != "" || isHostLikeNativeModel(ar.modelID, modelNameByNativeID[ar.modelID])

		if isHost {
			hostName := ar.nodeName
			if hostName == "" {
				hostName = ar.name
			}
			hostIP := ar.nodeAddress
			if hostIP == "" {
				hostIP = attrIP
			}
			// Try matching an existing CMDB host to avoid duplicates.
			var existing catalog.Doc
			pByNative := catalog.Where(catalog.HostKind)
			pByNative.Match("appid", app)
			pByNative.Add("(id=? OR payload->>'native_asset_id'=?)", ar.id)
			existing, err = catalog.First(ctx, envTx, pByNative)
			if err != nil {
				return nil, err
			}
			if existing == nil && ar.nodeID != "" {
				pByNode := catalog.Where(catalog.HostKind)
				pByNode.Match("appid", app)
				pByNode.Match("go_node_id", ar.nodeID)
				existing, err = catalog.First(ctx, envTx, pByNode)
				if err != nil {
					return nil, err
				}
			}
			if existing == nil && (hostName != "" || hostIP != "") {
				existing, err = FindHostMatch(ctx, envTx, app, hostName, hostIP)
				if err != nil {
					return nil, err
				}
			}
			created := existing == nil
			hostDoc := existing
			if created {
				hostDoc = catalog.Doc{
					"id":           ar.id,
					"appid":        app,
					"host_name":    hostName,
					"host_innerip": hostIP,
				}
			}
			hostDoc["native_asset_id"] = ar.id
			hostDoc["native_model_id"] = ar.modelID
			hostDoc["external_key"] = ar.extKey
			hostDoc["environment"] = ar.env
			hostDoc["business_group"] = ar.bizGroup
			hostDoc["resource_group"] = ar.resGroup
			if hostDoc.Str("group_id") == "" && ar.resGroup != "" {
				hostDoc["group_id"] = ar.resGroup
			}
			if hostDoc.Str("lifecycle_status") == "" || lifecycle == catalog.HostLifecycleRetired {
				hostDoc["lifecycle_status"] = lifecycle
			}
			if retiredAtStr != "" {
				hostDoc["retired_at"] = retiredAtStr
			}
			if hostRevision(hostDoc) < ar.revision {
				hostDoc["revision"] = ar.revision
			}
			if ar.nodeID != "" {
				hostDoc["go_node_id"] = ar.nodeID
				if ar.nodeEnv != "" {
					hostDoc["go_node_environment"] = ar.nodeEnv
				} else {
					hostDoc["go_node_environment"] = ar.env
				}
				if _, err = controlTx.ExecContext(ctx, `UPDATE node_agents SET host_asset_id=$2, retired_at=COALESCE(retired_at,$3) WHERE id=$1`, ar.nodeID, hostDoc.Str("id"), ar.retiredAt); err != nil {
					return nil, err
				}
			}
			hostDoc["channel_type"] = catalog.ComputeHostChannelType(hostDoc)
			if len(ar.attrs) > 0 {
				hostDoc["native_attrs"] = ar.attrs
				for k, v := range ar.attrs {
					if _, exists := hostDoc[k]; !exists {
						hostDoc[k] = v
					}
				}
			}
			_ = catalog.NormalizeHostMasterDataRefs(ctx, envTx, app, hostDoc)
			catalog.AssetChanges(hostDoc, actor, created)
			if err = catalog.Persist(ctx, envTx, catalog.HostKind, hostDoc, true); err != nil {
				return nil, err
			}
			if created {
				report.MigratedHostAssets++
			}
		} else {
			uid := modelUniqueByNativeID[ar.modelID]
			if uid == "" {
				uid = nativeModelUniqueID(ar.modelID)
			}
			kind := catalog.InstanceKind(uid)
			existing, err := catalog.ByID(ctx, envTx, kind, ar.id)
			if err != nil {
				return nil, err
			}
			created := existing == nil
			instDoc := existing
			if created {
				instDoc = catalog.Doc{
					"id":      ar.id,
					"inst_id": ar.id,
				}
			}
			instDoc["model_id"] = uid
			instDoc["appid"] = app
			instDoc["obj_name"] = ar.name
			instDoc["account_id"] = ar.extKey
			instDoc["native_asset_id"] = ar.id
			instDoc["native_model_id"] = ar.modelID
			instDoc["external_key"] = ar.extKey
			instDoc["environment"] = ar.env
			instDoc["business_group"] = ar.bizGroup
			instDoc["resource_group"] = ar.resGroup
			instDoc["revision"] = ar.revision
			instDoc["lifecycle_status"] = lifecycle
			if retiredAtStr != "" {
				instDoc["retired_at"] = retiredAtStr
			}
			for k, v := range ar.attrs {
				if k != "id" && k != "appid" && k != "model_id" && k != "inst_id" {
					instDoc[k] = v
				}
			}
			catalog.AssetChanges(instDoc, actor, created)
			if err = catalog.Persist(ctx, envTx, kind, instDoc, true); err != nil {
				return nil, err
			}
			if created {
				report.MigratedInstances++
			}
		}
	}

	// 4. Migrate legacy inventory_history (if still present prior to P4-12 drop) -> unified audit_env_events.
	var hasLegacyHistory bool
	if err = controlTx.QueryRowContext(ctx, `SELECT to_regclass('inventory_history') IS NOT NULL`).Scan(&hasLegacyHistory); err != nil {
		return nil, err
	}
	if hasLegacyHistory {
		hRows, err := controlTx.QueryContext(ctx, `SELECT seq, object_id, actor, action, reason, revision, at
			FROM inventory_history WHERE project_id=$1 ORDER BY seq ASC`, project)
		if err != nil {
			return nil, err
		}
		type histRow struct {
			seq                     int64
			objectID, actor, action string
			reason                  string
			revision                int
			at                      time.Time
		}
		var histories []histRow
		for hRows.Next() {
			var hr histRow
			if err = hRows.Scan(&hr.seq, &hr.objectID, &hr.actor, &hr.action, &hr.reason, &hr.revision, &hr.at); err != nil {
				hRows.Close()
				return nil, err
			}
			histories = append(histories, hr)
		}
		if err = hRows.Err(); err != nil {
			hRows.Close()
			return nil, err
		}
		hRows.Close()

		for _, hr := range histories {
			legacyRef := fmt.Sprintf("inventory_history:%d", hr.seq)
			var exists bool
			if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM audit_env_events WHERE project_id=$1 AND legacy_ref=$2
			)`, project, legacyRef).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				if err = audit.RecordEnv(ctx, controlTx, audit.Event{
					OccurredAt:   hr.at,
					ProjectID:    project,
					ActorID:      hr.actor,
					Action:       "inventory." + hr.action,
					ResourceType: "cmdb",
					ResourceID:   hr.objectID,
					Outcome:      "success",
					Detail: map[string]any{
						"reason":   hr.reason,
						"revision": hr.revision,
						"seq":      hr.seq,
					},
					LegacyRef: legacyRef,
				}); err != nil {
					return nil, err
				}
				report.MigratedHistories++
			}
		}
	}

	// 5. Backfill 1:1 Go node & Salt minion channel links.
	linkedGo, linkedSalt, err := BackfillHostExecutionChannelsTx(ctx, controlTx, envTx, project, app, actor)
	if err != nil {
		return nil, err
	}
	report.LinkedGoNodes = linkedGo
	report.LinkedSaltBindings = linkedSalt
	return report, nil
}

// HostAssetView is the unified /api/v1 representation of a host asset combining
// CMDB identity, execution channel (Go Agent / Salt), lifecycle state, and master data.
type HostAssetView struct {
	ID                string         `json:"id" label:"主机编号" desc:"主机资产唯一标识"`
	HostName          string         `json:"hostName" label:"主机名" desc:"环境内唯一主机名"`
	Address           string         `json:"address" label:"IP 地址" desc:"主机内网或管理 IP 地址"`
	LifecycleStatus   string         `json:"lifecycleStatus" label:"生命周期" desc:"主机当前生命周期状态（planned、active、maintenance、retired）"`
	RetiredAt         string         `json:"retiredAt,omitempty" label:"退役时间" desc:"主机退役时间（RFC3339）"`
	RetireReason      string         `json:"retireReason,omitempty" label:"退役原因" desc:"主机退役原因说明"`
	Revision          int            `json:"revision" label:"修订版本" desc:"主机资产修订版本号"`
	ChannelType       string         `json:"channelType" label:"执行通道" desc:"当前有效执行通道类型（agent、salt、none）"`
	GoNodeID          string         `json:"goNodeId,omitempty" label:"Go Agent 节点编号" desc:"关联的 Go Agent 执行节点唯一编号"`
	GoNodeEnvironment string         `json:"goNodeEnvironment,omitempty" label:"节点归属目标" desc:"Go Agent 节点登记的部署目标环境"`
	GoNodeOnline      bool           `json:"goNodeOnline" label:"Go Agent 在线状态" desc:"Go Agent 节点最近两分钟内是否有有效心跳"`
	SaltMasterID      int64          `json:"saltMasterId,omitempty" label:"Salt 主控编号" desc:"关联的 Salt Master 标识"`
	SaltMinionID      string         `json:"saltMinionId,omitempty" label:"Salt Minion 标识" desc:"关联的 Salt Minion 名称"`
	EnterpriseID      string         `json:"enterpriseId,omitempty" label:"企业编号" desc:"基础数据中的所属企业标识"`
	RegionID          string         `json:"regionId,omitempty" label:"区域编号" desc:"基础数据中的所属区域标识"`
	RegionCode        string         `json:"regionCode,omitempty" label:"区域编码" desc:"所属区域编码"`
	RegionName        string         `json:"regionName,omitempty" label:"区域名称" desc:"所属区域展示名称"`
	SecurityZoneID    string         `json:"securityZoneId,omitempty" label:"安全域编号" desc:"基础数据中的所属安全域标识"`
	SecurityZoneName  string         `json:"securityZoneName,omitempty" label:"安全域名称" desc:"所属安全域展示名称"`
	BusinessGroup     string         `json:"businessGroup,omitempty" label:"业务节点" desc:"所属业务分组或模块"`
	TopologyNode      string         `json:"topologyNode,omitempty" label:"拓扑节点" desc:"关联的业务拓扑节点"`
	OSInfo            string         `json:"osInfo,omitempty" label:"系统版本" desc:"采集到的操作系统版本信息"`
	Arch              string         `json:"arch,omitempty" label:"架构" desc:"主机 CPU 架构"`
	CPU               int64          `json:"cpu,omitempty" label:"CPU 核数" desc:"采集到的逻辑 CPU 核数"`
	MemoryBytes       int64          `json:"memoryBytes,omitempty" label:"内存字节数" desc:"采集到的物理内存总容量（字节）"`
	NativeAssetID     string         `json:"nativeAssetId,omitempty" label:"旧资产编号" desc:"兼容迁移前的原生资产编号"`
	ActiveRequest     *HostReqView   `json:"activeRequest,omitempty" label:"当前使用登记" desc:"当前生效中的主机使用登记记录"`
	FieldSources      map[string]any `json:"fieldSources,omitempty" label:"字段来源" desc:"各字段值的维护来源（采集、手工、规则）"`
}

// HostReqView represents a resource request attached to a host asset.
type HostReqView struct {
	ID            string    `json:"id" label:"使用登记编号" desc:"主机使用登记记录唯一标识"`
	AssetID       string    `json:"assetId" label:"主机编号" desc:"关联的主机资产编号"`
	AssetName     string    `json:"assetName" label:"主机名" desc:"关联的主机名称"`
	Requester     string    `json:"requester" label:"登记人编号" desc:"发起登记的用户账号编号"`
	RequesterName string    `json:"requesterName" label:"登记人姓名" desc:"发起登记的用户显示名称"`
	Purpose       string    `json:"purpose" label:"使用用途" desc:"主机使用用途说明"`
	State         string    `json:"state" label:"登记状态" desc:"使用登记状态（assigned、returned 及历史兼容状态）"`
	Revision      int       `json:"revision" label:"修订版本" desc:"使用登记记录版本号"`
	Reason        string    `json:"reason" label:"说明与审计依据" desc:"使用人、用途、到期时间或归还说明"`
	CreatedAt     time.Time `json:"createdAt" label:"创建时间" desc:"登记记录创建时间"`
	UpdatedAt     time.Time `json:"updatedAt" label:"更新时间" desc:"登记记录最近更新时间"`
}

func (s *NativeService) registerHostAssetRoutes(m *http.ServeMux) {
	const p = "/environments/{project}/hosts"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "查询环境主机资产列表"}, s.handleListHosts)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p, Permission: perm.PermCMDBAssetWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "登记环境主机资产", Request: CreateHostRequest{}, Response: HostAssetView{}}, s.handleCreateHost)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/batch-delete", Permission: perm.PermCMDBAssetWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "cmdb", Summary: "批量删除主机资产（标记删除，数据保留；有一台不能删时整批都不删）", Request: DeleteHostsRequest{}, Response: DeleteHostsResult{}}, s.handleDeleteHosts)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/{hostId}", Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId", Tag: "cmdb", Summary: "查询环境主机资产详情"}, s.handleGetHost)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: p + "/{hostId}/lifecycle", Permission: perm.PermCMDBAssetWrite, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId", Tag: "cmdb", Summary: "变更主机生命周期状态", Request: UpdateHostLifecycleRequest{}, Response: HostAssetView{}}, s.handleHostLifecycle)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/{hostId}/requests", Permission: perm.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId", Tag: "cmdb", Summary: "查询主机使用登记记录"}, s.handleListHostRequests)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/{hostId}/requests", Permission: perm.PermCMDBRequestCreate, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId", Tag: "cmdb", Summary: "登记主机使用", Request: CreateHostUsageRequest{}, Response: HostReqView{}}, s.handleCreateHostRequest)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/{hostId}/requests/{requestId}/return", Permission: perm.PermCMDBRequestCreate, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId", Tag: "cmdb", Summary: "归还主机使用登记", Request: ReturnHostUsageRequest{}, Response: HostReqView{}}, s.handleReturnHostRequest)
}

func (s *NativeService) buildHostAssetViews(ctx context.Context, project, app string, envQ catalog.Reader, hosts []catalog.Doc) ([]HostAssetView, error) {
	if len(hosts) == 0 {
		return []HostAssetView{}, nil
	}
	// Load live Go node state for project.
	type nodeLive struct {
		id, name, address, env, hostAssetID string
		online                              bool
		retired                             bool
	}
	nodeByID := map[string]nodeLive{}
	nodeByAsset := map[string]nodeLive{}
	nodeByNameIP := map[[2]string]nodeLive{}
	if rows, err := s.DB.QueryContext(ctx, `SELECT id, name, coalesce(address,''), environment, coalesce(host_asset_id,''),
		(disabled_at IS NULL AND retired_at IS NULL AND last_seen IS NOT NULL AND last_seen >= statement_timestamp() - `+agentproto.OnlineWindowSQL+`),
		(retired_at IS NOT NULL)
		FROM node_agents WHERE project_id=$1`, project); err == nil {
		for rows.Next() {
			var nl nodeLive
			if err = rows.Scan(&nl.id, &nl.name, &nl.address, &nl.env, &nl.hostAssetID, &nl.online, &nl.retired); err == nil {
				nodeByID[nl.id] = nl
				if nl.hostAssetID != "" {
					nodeByAsset[nl.hostAssetID] = nl
				}
				nodeByNameIP[[2]string{strings.ToLower(nl.name), strings.TrimSpace(nl.address)}] = nl
			}
		}
		_ = rows.Err()
		rows.Close()
	}

	// Load live Salt bindings for app.
	type saltLive struct {
		masterID int64
		minionID string
	}
	saltByAsset := map[string]saltLive{}
	saltSynced := false
	saltTable := "node_salt_minion_bindings"
	if catalog.TableExistsIn(ctx, envQ, saltTable) {
		if rows, err := envQ.QueryContext(ctx, `SELECT asset_id, master_id, minion_id FROM `+saltTable+` WHERE app_id=$1`, app); err == nil {
			for rows.Next() {
				var aid, mid string
				var masterID int64
				if err = rows.Scan(&aid, &masterID, &mid); err == nil {
					saltByAsset[aid] = saltLive{masterID: masterID, minionID: mid}
				}
			}
			if rows.Err() == nil {
				saltSynced = true
			}
			rows.Close()
		}
	}

	// Load master data lookup map.
	masterByID := map[string]catalog.MasterDataNode{}
	if nodes, err := catalog.ReadMasterDataNodes(ctx, envQ, app); err == nil {
		for _, n := range nodes {
			masterByID[n.SourceID] = n
		}
	}

	// Load active (requested/assigned) resource requests for project.
	reqByAsset := map[string]*HostReqView{}
	if rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.asset_id, COALESCE(NULLIF(r.asset_name,''), r.asset_id),
		r.requester, COALESCE(u.name, r.requester), r.purpose, r.state, r.revision, r.reason, r.created_at, r.updated_at
		FROM approval_resource_requests r LEFT JOIN iam_users u ON u.id=r.requester
		WHERE r.project_id=$1 AND r.state IN ('requested','assigned')
		ORDER BY CASE r.state WHEN 'assigned' THEN 0 ELSE 1 END, r.updated_at DESC`, project); err == nil {
		for rows.Next() {
			var rv HostReqView
			if err = rows.Scan(&rv.ID, &rv.AssetID, &rv.AssetName, &rv.Requester, &rv.RequesterName,
				&rv.Purpose, &rv.State, &rv.Revision, &rv.Reason, &rv.CreatedAt, &rv.UpdatedAt); err == nil {
				if _, exists := reqByAsset[rv.AssetID]; !exists {
					copyRV := rv
					reqByAsset[rv.AssetID] = &copyRV
				}
			}
		}
		_ = rows.Err()
		rows.Close()
	}

	views := make([]HostAssetView, 0, len(hosts))
	for _, h := range hosts {
		id := h.Str("id")
		v := HostAssetView{
			ID:                id,
			HostName:          h.Str("host_name"),
			Address:           h.Str("host_innerip"),
			LifecycleStatus:   catalog.NormalizeHostLifecycle(h.Str("lifecycle_status")),
			RetiredAt:         h.Str("retired_at"),
			RetireReason:      h.Str("retire_reason"),
			Revision:          hostRevision(h),
			GoNodeID:          h.Str("go_node_id"),
			GoNodeEnvironment: h.Str("go_node_environment"),
			SaltMasterID:      catalog.HostInt64(h["salt_master_id"]),
			SaltMinionID:      h.Str("salt_minion_id"),
			EnterpriseID:      h.Str("enterprise_id"),
			RegionID:          h.Str("region_id"),
			RegionCode:        h.Str("region_code"),
			RegionName:        h.Str("region_name"),
			SecurityZoneID:    h.Str("security_area_id"),
			SecurityZoneName:  h.Str("group_name"),
			BusinessGroup:     h.Str("business_group"),
			TopologyNode:      h.Str("topology_node"),
			OSInfo:            h.Str("os_info"),
			Arch:              h.Str("uname"),
			CPU:               catalog.HostInt64(h["cpu"]),
			MemoryBytes:       catalog.HostInt64(h["memory_size"]),
			NativeAssetID:     h.Str("native_asset_id"),
		}
		if v.SecurityZoneID == "" {
			v.SecurityZoneID = h.Str("group_id")
		}
		if v.SecurityZoneID == "" {
			v.SecurityZoneID = h.Str("security_area")
		}
		if src, ok := h[catalog.FieldSourcesKey].(map[string]any); ok {
			v.FieldSources = src
		}
		// Enrich Go node live state.
		var nl nodeLive
		var hasNode bool
		if v.GoNodeID != "" {
			nl, hasNode = nodeByID[v.GoNodeID]
		}
		if !hasNode {
			nl, hasNode = nodeByAsset[id]
		}
		if !hasNode {
			nl, hasNode = nodeByNameIP[[2]string{strings.ToLower(v.HostName), strings.TrimSpace(v.Address)}]
		}
		if hasNode {
			v.GoNodeID = nl.id
			v.GoNodeEnvironment = nl.env
			v.GoNodeOnline = nl.online
			if nl.retired {
				v.LifecycleStatus = catalog.HostLifecycleRetired
			}
		}
		// Enrich Salt live state from authoritative node_salt_minion_bindings when available.
		if sl, ok := saltByAsset[id]; ok {
			v.SaltMasterID = sl.masterID
			v.SaltMinionID = sl.minionID
		} else if saltSynced {
			v.SaltMasterID = 0
			v.SaltMinionID = ""
		}
		switch {
		case v.GoNodeID != "":
			v.ChannelType = catalog.HostChannelAgent
		case v.SaltMasterID > 0 && v.SaltMinionID != "":
			v.ChannelType = catalog.HostChannelSalt
		default:
			v.ChannelType = catalog.HostChannelNone
		}
		// Enrich master-data labels.
		if zn, ok := masterByID[v.SecurityZoneID]; ok {
			v.SecurityZoneName = zn.SourceName
			if v.RegionID == "" && zn.RegionID != "" {
				v.RegionID = zn.RegionID
			}
			if v.EnterpriseID == "" && zn.EnterpriseID != "" {
				v.EnterpriseID = zn.EnterpriseID
			}
		}
		if rn, ok := masterByID[v.RegionID]; ok {
			v.RegionName = rn.SourceName
			if v.RegionCode == "" {
				v.RegionCode = rn.Code
			}
			if v.EnterpriseID == "" && rn.EnterpriseID != "" {
				v.EnterpriseID = rn.EnterpriseID
			}
		}
		if req := reqByAsset[id]; req != nil {
			v.ActiveRequest = req
		} else if v.NativeAssetID != "" {
			v.ActiveRequest = reqByAsset[v.NativeAssetID]
		}
		views = append(views, v)
	}
	return views, nil
}

func (s *NativeService) handleListHosts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", appID)
	hosts, err := catalog.Many(ctx, hostDB, p, "(payload->>'last_updated_date') DESC NULLS LAST, seq", catalog.SearchLimit, 0)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, hosts)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	lifecycle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lifecycle")))
	channel := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("channel")))
	regionID := strings.TrimSpace(r.URL.Query().Get("regionId"))
	zoneID := strings.TrimSpace(r.URL.Query().Get("securityZoneId"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	filtered := make([]HostAssetView, 0, len(views))
	for _, v := range views {
		if lifecycle != "" && v.LifecycleStatus != lifecycle {
			continue
		}
		if channel != "" && v.ChannelType != channel {
			continue
		}
		if regionID != "" && v.RegionID != regionID && v.RegionCode != regionID {
			continue
		}
		if zoneID != "" && v.SecurityZoneID != zoneID {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(v.HostName), q) && !strings.Contains(strings.ToLower(v.Address), q) {
			continue
		}
		filtered = append(filtered, v)
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": filtered, "total": len(filtered)})
}

func (s *NativeService) handleGetHost(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, project, hostID := r.Context(), r.PathValue("project"), r.PathValue("hostId")
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	host, err := HostRecord(ctx, hostDB, appID, hostID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, 404, "主机资产不存在")
		return
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []catalog.Doc{host})
	if err != nil || len(views) == 0 {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, views[0])
}

func (s *NativeService) handleCreateHost(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	in, fe, skip, ok := decodeCreateHostRequest(w, r)
	if !ok {
		return
	}
	lifecycle := validateCreateHostRequest(&fe, &in, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := hostDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = catalog.CatalogLock(ctx, tx, appID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	payload := catalog.Doc{
		"host_name":        in.HostName,
		"host_innerip":     in.Address,
		"lifecycle_status": lifecycle,
		"channel_type":     catalog.HostChannelNone,
		"revision":         1,
	}
	var refFields httpx.FieldErrors
	if in.RegionID != "" {
		node, err := catalog.ResolveMasterDataNode(ctx, tx, appID, "m_region", in.RegionID)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if node != nil {
			payload["region_id"] = node.SourceID
			payload["region_code"] = node.Code
			payload["region_name"] = node.SourceName
			if node.EnterpriseID != "" {
				payload["enterprise_id"] = node.EnterpriseID
			}
		} else {
			hasRegions, _ := catalog.HasMasterDataLevel(ctx, tx, appID, "m_region")
			if hasRegions {
				refFields.Add("regionId", "区域在基础数据中不存在")
			} else {
				payload["region_code"] = in.RegionID
			}
		}
	}
	if in.SecurityZoneID != "" {
		node, err := catalog.ResolveMasterDataNode(ctx, tx, appID, "m_security_area", in.SecurityZoneID)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if node != nil {
			payload["security_area_id"] = node.SourceID
			payload["security_area"] = node.SourceID
			payload["security_area_code"] = node.Code
			payload["group_id"] = node.SourceID
			payload["group_name"] = node.SourceName
			if node.RegionID != "" && payload["region_id"] == nil {
				if reg, _ := catalog.ResolveMasterDataNode(ctx, tx, appID, "m_region", node.RegionID); reg != nil {
					payload["region_id"] = reg.SourceID
					payload["region_code"] = reg.Code
					payload["region_name"] = reg.SourceName
				}
			}
			if node.EnterpriseID != "" && payload["enterprise_id"] == nil {
				payload["enterprise_id"] = node.EnterpriseID
			}
		} else {
			hasAreas, _ := catalog.HasMasterDataLevel(ctx, tx, appID, "m_security_area")
			if hasAreas {
				refFields.Add("securityZoneId", "安全域在基础数据中不存在")
			} else {
				payload["group_id"] = in.SecurityZoneID
				payload["security_area"] = in.SecurityZoneID
			}
		}
	}
	if refFields.Any() {
		httpx.FailFields(w, refFields.List())
		return
	}
	existing, err := FindHostMatch(ctx, tx, appID, in.HostName, in.Address)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if existing != nil {
		httpx.Fail(w, http.StatusConflict, "主机名或 IP 地址在当前环境已存在")
		return
	}
	if in.BusinessGroup != "" {
		payload["business_group"] = in.BusinessGroup
	}
	if in.Description != "" {
		payload["description"] = in.Description
	}
	if len(in.Labels) > 0 {
		lbls := map[string]any{}
		for k, v := range in.Labels {
			lbls[k] = v
		}
		payload["labels"] = lbls
	}
	created, err := SaveManagedHostWithSource(ctx, tx, project, appID, actor.ID, payload, catalog.FieldSourceManual)
	if err != nil {
		writeCreateHostSaveError(w, r, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if aTx, err := s.DB.BeginTx(ctx, nil); err == nil {
		_ = audit.Record(ctx, aTx, project, actor.ID, "cmdb.host.create", created.Str("id"))
		_ = aTx.Commit()
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []catalog.Doc{created})
	if err != nil || len(views) == 0 {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, views[0])
}

// Serialize admission against retirement and deletion. Re-read membership
// and the session after the waits, never rely on a role from a cached view.
func lockHostWrite(r *http.Request, tx *sql.Tx, actor httpx.Actor, project, app string) error {
	ctx := r.Context()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	if err := catalog.CatalogLock(ctx, tx, app); err != nil {
		return err
	}
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u JOIN env_environments e ON e.id=$1
 JOIN env_storages s ON s.environment_id=e.id AND s.namespace=current_schema()
 WHERE u.id=$2 AND u.account_status='active' AND e.deleted_at IS NULL AND NOT e.maintenance_readonly
 AND to_regclass('cmdb_instances')=to_regclass(quote_ident(s.namespace)||'.cmdb_instances')
 FOR SHARE OF u,e,s`, project, actor.ID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) || actor.SubjectType == store.SubjectTypeServiceAccount {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境或账号不可用"}
	}
	if err != nil {
		return err
	}
	if !admin {
		var level string
		err = tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, project, actor.ID).Scan(&level)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: 404, Message: "环境不存在"}
		}
		if err != nil {
			return err
		}
		if level != "manage" && level != "operate" {
			return &httpx.ReleaseError{Status: 403, Message: "当前成员无权修改主机"}
		}
	}
	var ok bool
	if raw, bearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); bearer {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE owner_type='user' AND owner_id=$1 AND token_hash=$2
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, actor.ID, store.TokenDigest(raw)).Scan(&ok)
	} else if cookie, e := r.Cookie(httpx.SessionCookieName); e == nil && actor.SubjectType != store.SubjectTypePersonalToken {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_sessions WHERE user_id=$1 AND token_hash=$2
 AND expires_at>clock_timestamp() AND last_seen_at>clock_timestamp()-(coalesce(
 (SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, actor.ID, store.TokenDigest(cookie.Value)).Scan(&ok)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !ok {
		return &httpx.ReleaseError{Status: 401, Message: "认证已失效，请重新登录"}
	}
	return nil
}

func (s *NativeService) handleHostLifecycle(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, project, hostID := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("hostId"))
	in, fe, skip, ok := decodeUpdateHostLifecycleRequest(w, r)
	if !ok {
		return
	}
	status := validateUpdateHostLifecycleRequest(&fe, hostID, &in, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// The environment pool resolves its own CMDB tables and the control
	// tables together. The transition, channel updates and audit must commit
	// in the same transaction.
	tx, err := hostDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = lockHostWrite(r, tx, actor, project, appID); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	updated, err := transitionHostLifecycle(ctx, tx, tx, project, appID, actor.ID, hostID, status, in.Reason, in.Revision)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []catalog.Doc{updated})
	if err != nil || len(views) == 0 {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, views[0])
}

func (s *NativeService) handleListHostRequests(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, project, hostID := r.Context(), r.PathValue("project"), r.PathValue("hostId")
	hostDB, appID, err := s.ResolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	host, err := HostRecord(ctx, hostDB, appID, hostID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, 404, "主机资产不存在")
		return
	}
	ids := []string{hostID}
	if nid := host.Str("native_asset_id"); nid != "" && nid != hostID {
		ids = append(ids, nid)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.asset_id, COALESCE(NULLIF(r.asset_name,''), $3),
		r.requester, COALESCE(u.name, r.requester), r.purpose, r.state, r.revision, r.reason, r.created_at, r.updated_at
		FROM approval_resource_requests r LEFT JOIN iam_users u ON u.id=r.requester
		WHERE r.project_id=$1 AND r.asset_id=ANY($2::text[])
		ORDER BY r.updated_at DESC, r.id`, project, pq.Array(ids), host.Str("host_name"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []HostReqView{}
	for rows.Next() {
		var rv HostReqView
		if err = rows.Scan(&rv.ID, &rv.AssetID, &rv.AssetName, &rv.Requester, &rv.RequesterName,
			&rv.Purpose, &rv.State, &rv.Revision, &rv.Reason, &rv.CreatedAt, &rv.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, rv)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": items})
}

func (s *NativeService) handleCreateHostRequest(w http.ResponseWriter, r *http.Request) {
	s.writeHostUsage(w, r, false)
}

func (s *NativeService) handleReturnHostRequest(w http.ResponseWriter, r *http.Request) {
	s.writeHostUsage(w, r, true)
}

// Keep legacy keyless callers. When a key is supplied, commit the exact
// success response, the usage change and its audit together. The normal
// route response cache wraps an independent transaction, so do not stack it
// on the atomic wrapper here.
func (s *NativeService) writeHostUsage(w http.ResponseWriter, r *http.Request, returning bool) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	project := r.PathValue("project")
	db, app, err := s.ResolveHostDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	status := http.StatusCreated
	if returning {
		status = http.StatusOK
	}
	write := func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, commit bool) {
		hostID := strings.TrimSpace(r.PathValue("hostId"))
		reqID := strings.TrimSpace(r.PathValue("requestId"))
		var in CreateHostUsageRequest
		var reason string
		if returning {
			data, fe, skip, ok := decodeReturnHostUsageRequest(w, r)
			if !ok {
				return
			}
			reason = validateReturnHostUsageRequest(&fe, hostID, reqID, &data, skip)
			if fe.Any() {
				httpx.FailFields(w, fe.List())
				return
			}
		} else {
			data, fe, skip, ok := decodeCreateHostUsageRequest(w, r)
			if !ok {
				return
			}
			data.Purpose = validateCreateHostUsageRequest(&fe, hostID, &data, skip)
			if fe.Any() {
				httpx.FailFields(w, fe.List())
				return
			}
			in = data
		}
		// Do not read eligibility before the same catalog lock used by
		// retirement and deletion. Both host identifiers can carry a lease.
		if err := lockHostWrite(r, tx, actor, project, app); err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
		rv, err := saveHostUsage(r.Context(), tx, actor, project, app, hostID, reqID, reason, in)
		if err != nil {
			catalog.InventoryError(w, err)
			return
		}
		if commit {
			if err := tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
		httpx.WriteJSON(w, status, rv)
	}
	if keys := r.Header.Values(httpx.IdempotencyKeyHeader); len(keys) > 0 {
		if len(keys) != 1 {
			httpx.Fail(w, 400, "请只提供一个幂等键")
			return
		}
		httpx.AtomicIdempotency(db, func(*http.Request) string { return actor.ID }, func(out http.ResponseWriter, r *http.Request, tx *sql.Tx) {
			write(out, r, tx, false)
		})(w, r)
		return
	}
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	write(w, r, tx, true)
}

func saveHostUsage(ctx context.Context, tx *sql.Tx, actor httpx.Actor, project, app, hostID, reqID, reason string, in CreateHostUsageRequest) (HostReqView, error) {
	var rv HostReqView
	doc, err := HostRecord(ctx, tx, app, hostID)
	if err != nil {
		return rv, err
	}
	if doc == nil || doc.Str("id") != hostID || doc.Str("appid") != app {
		if reqID != "" {
			return rv, httpx.ReleaseConflict("主机使用记录不存在或已归还")
		}
		return rv, &httpx.ReleaseError{Status: 404, Message: "主机资产不存在"}
	}
	ids := []string{hostID}
	if native := doc.Str("native_asset_id"); native != "" && native != hostID {
		ids = append(ids, native)
	}
	var row *sql.Row
	var action string
	detail := map[string]any{"hostId": hostID}
	if reqID == "" {
		if catalog.IsHostDocRetired(doc) {
			return rv, httpx.ReleaseConflict("已退役主机不能登记使用")
		}
		var used bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_resource_requests
 WHERE project_id=$1 AND asset_id=ANY($2::text[]) AND state IN ('requested','assigned'))`, project, pq.Array(ids)).Scan(&used); err != nil {
			return rv, err
		}
		if used {
			return rv, httpx.ReleaseConflict("主机仍有未结的使用记录")
		}
		reqID = store.UID()
		reason = in.Purpose
		if in.User != "" {
			reason = "使用人：" + in.User + "；用途：" + reason
		}
		if in.ExpiresAt != "" {
			reason += "；到期时间：" + in.ExpiresAt
		}
		row = tx.QueryRowContext(ctx, `INSERT INTO approval_resource_requests(project_id,id,asset_id,asset_name,requester,purpose,state,actor,reason)
 VALUES($1,$2,$3,$4,$5,$6,'assigned',$5,$7)
 RETURNING id,asset_id,asset_name,requester,purpose,state,revision,reason,created_at,updated_at`, project, reqID, hostID, doc.Str("host_name"), actor.ID, in.Purpose, reason)
		action = "cmdb.host.usage.register"
		detail["user"], detail["purpose"], detail["expiresAt"] = in.User, in.Purpose, in.ExpiresAt
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE approval_resource_requests SET state='returned', actor=$3,reason=$4,revision=revision+1,updated_at=now()
 WHERE project_id=$1 AND id=$2 AND asset_id=ANY($5::text[]) AND state='assigned'
 RETURNING id,asset_id,asset_name,requester,purpose,state,revision,reason,created_at,updated_at`, project, reqID, actor.ID, reason, pq.Array(ids))
		action = "cmdb.host.usage.return"
		detail["reason"] = reason
	}
	err = row.Scan(&rv.ID, &rv.AssetID, &rv.AssetName, &rv.Requester, &rv.Purpose, &rv.State, &rv.Revision, &rv.Reason, &rv.CreatedAt, &rv.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return rv, httpx.ReleaseConflict("主机使用记录不存在或已归还")
	}
	if err != nil {
		return rv, err
	}
	// A different operator may have returned the record. The display name
	// always follows the original requester, as in GET /requests.
	if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT name FROM iam_users WHERE id=$1),$1)`, rv.Requester).Scan(&rv.RequesterName); err != nil {
		return rv, err
	}
	detail["revision"] = rv.Revision
	err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: project, ActorID: actor.ID, ActorName: actor.Name, Action: action,
		ResourceType: "host", ResourceID: reqID, Outcome: "success", Detail: detail})
	return rv, err
}

func isStandardHostSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		c := code[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func logSafeHostError(w http.ResponseWriter, r *http.Request, op string, status int, err error) {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	reqID := httpx.SetRequestID(w.Header(), src)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && isStandardHostSQLState(string(pgErr.Code)) {
		log.Printf("request failed id=%s op=%s status=%d (type=%T sqlstate=%s)", reqID, op, status, err, pgErr.Code)
		return
	}
	log.Printf("request failed id=%s op=%s status=%d (type=%T)", reqID, op, status, err)
}

func writeCreateHostSaveError(w http.ResponseWriter, r *http.Request, err error) {
	if msg, ok := catalog.BusinessErrorMessage(err); ok {
		switch msg {
		case "required param host_innerip is blank or is not valid.":
			httpx.FailField(w, "address", "请输入有效的 IP 地址")
		case "required param host_name is blank contains more than 32 characters.":
			httpx.FailField(w, "hostName", "主机名不能为空且长度不能超过 32 个字符")
		case "required param host_name is not valid.":
			httpx.FailField(w, "hostName", "主机名只能由字母、数字、点、下划线和短横线组成")
		case "The host(host_name or host_innerip) already exists!":
			httpx.Fail(w, http.StatusConflict, "主机名或 IP 地址在当前环境已存在")
		default:
			if strings.TrimSpace(msg) == "" {
				msg = "主机资产信息校验未通过"
			}
			httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		}
		return
	}
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			logSafeHostError(w, r, "cmdb.host.create", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "主机名或 IP 地址在当前环境已存在")
			return
		case "23503", "23514":
			logSafeHostError(w, r, "cmdb.host.create", http.StatusUnprocessableEntity, err)
			httpx.Fail(w, http.StatusUnprocessableEntity, "主机引用的对象或输入参数无效")
			return
		}
	}
	httpx.InternalError(w, err)
}
