package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

const (
	HostLifecyclePlanned     = "planned"
	HostLifecycleActive      = "active"
	HostLifecycleMaintenance = "maintenance"
	HostLifecycleRetired     = "retired"

	HostChannelAgent = "agent"
	HostChannelSalt  = "salt"
	HostChannelNone  = "none"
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

// NormalizeHostLifecycle returns a canonical lifecycle status, defaulting empty to active.
func NormalizeHostLifecycle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case HostLifecyclePlanned:
		return HostLifecyclePlanned
	case HostLifecycleMaintenance:
		return HostLifecycleMaintenance
	case HostLifecycleRetired:
		return HostLifecycleRetired
	case "", HostLifecycleActive:
		return HostLifecycleActive
	default:
		return ""
	}
}

// IsHostDocRetired reports whether a CMDB host document is in retired state.
func IsHostDocRetired(host doc) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(host.str("lifecycle_status")), HostLifecycleRetired) {
		return true
	}
	return strings.TrimSpace(host.str("retired_at")) != ""
}

func computeHostChannelType(host doc) string {
	if host == nil {
		return HostChannelNone
	}
	if strings.TrimSpace(host.str("go_node_id")) != "" {
		return HostChannelAgent
	}
	if strings.TrimSpace(host.str("salt_minion_id")) != "" && hostInt64(host["salt_master_id"]) > 0 {
		return HostChannelSalt
	}
	return HostChannelNone
}

func hostInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

func hostRevision(host doc) int {
	rev := int(hostInt64(host["revision"]))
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
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		hostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	host["go_node_id"] = nodeID
	if nodeEnv != "" {
		host["go_node_environment"] = nodeEnv
	}
	host["channel_type"] = computeHostChannelType(host)
	if host.str("lifecycle_status") == "" {
		host["lifecycle_status"] = HostLifecycleActive
	}
	if actor != "" {
		assetChanges(host, actor, false)
	}
	return persist(ctx, envTx, hostKind, host, true)
}

// SyncHostSaltChannelTx updates a CMDB host document's Salt execution channel fields
// when a Salt Minion binding is written (masterID > 0) or removed (masterID == 0).
func SyncHostSaltChannelTx(ctx context.Context, envTx *sql.Tx, app, hostID string, masterID int64, minionID, actor string) error {
	if envTx == nil || hostID == "" {
		return nil
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		hostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var host doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return err
	}
	if masterID > 0 && strings.TrimSpace(minionID) != "" {
		host["salt_master_id"] = masterID
		host["salt_minion_id"] = strings.TrimSpace(minionID)
	} else {
		delete(host, "salt_master_id")
		delete(host, "salt_minion_id")
	}
	host["channel_type"] = computeHostChannelType(host)
	if host.str("lifecycle_status") == "" {
		host["lifecycle_status"] = HostLifecycleActive
	}
	if actor != "" {
		assetChanges(host, actor, false)
	}
	return persist(ctx, envTx, hostKind, host, true)
}

func tableExistsIn(ctx context.Context, q reader, name string) bool {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// CheckHostRetirableTx enforces 方案 6.1 retirement guards: a host with pending or
// assigned resource requests or in-flight release/ops/salt/node tasks cannot be retired.
func CheckHostRetirableTx(ctx context.Context, controlQ, envQ reader, project, app string, host doc) (string, error) {
	if host == nil {
		return "", invalid("主机资产不存在")
	}
	hostID := host.str("id")
	nativeAssetID := host.str("native_asset_id")
	hostName := host.str("host_name")
	hostIP := host.str("host_innerip")
	nodeID := host.str("go_node_id")

	assetIDs := []string{hostID}
	if nativeAssetID != "" && nativeAssetID != hostID {
		assetIDs = append(assetIDs, nativeAssetID)
	}

	// 1. Check pending or assigned resource requests in control DB.
	var hasReq bool
	if err := controlQ.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM inventory_requests
		WHERE project_id=$1 AND asset_id=ANY($2::text[]) AND state IN ('requested','assigned')
	)`, project, pq.Array(assetIDs)).Scan(&hasReq); err != nil {
		return "", err
	}
	if hasReq {
		return "主机仍有未结或已分配的资源申请，无法退役", nil
	}

	// Collect all matching Go node IDs (linked by go_node_id, host_asset_id, or exact name+address).
	nodeIDs := []string{}
	seenNode := map[string]bool{}
	if nodeID != "" {
		nodeIDs = append(nodeIDs, nodeID)
		seenNode[nodeID] = true
	}
	if rows, err := controlQ.QueryContext(ctx, `SELECT id FROM nodes
		WHERE project_id=$1 AND (
			host_asset_id=$2
			OR ($3<>'' AND name=$3 AND ($4='' OR address=$4))
		)`, project, hostID, hostName, hostIP); err == nil {
		for rows.Next() {
			var nid string
			if err = rows.Scan(&nid); err == nil && nid != "" && !seenNode[nid] {
				seenNode[nid] = true
				nodeIDs = append(nodeIDs, nid)
			}
		}
		rows.Close()
	}

	// 2. Check in-flight release tasks and node lifecycle/install tasks in control DB.
	if len(nodeIDs) > 0 {
		var busyControl bool
		err := controlQ.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM relay_release_tasks WHERE node_id=ANY($1::text[]) AND status IN ('queued','running'))
			OR EXISTS(SELECT 1 FROM relay_node_lifecycle WHERE node_id=ANY($1::text[]) AND status IN ('queued','leased'))
			OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE node_id=ANY($1::text[]) AND status IN ('queued','leased'))`,
			pq.Array(nodeIDs)).Scan(&busyControl)
		if err != nil {
			return "", err
		}
		if busyControl {
			return "主机仍有在途发布任务或节点操作，无法退役", nil
		}
	}

	// 3. Check in-flight basic ops jobs and Salt jobs in env DB.
	if envQ != nil {
		basicTable := store.LegacyTablePrefix + "basic_targets"
		if tableExistsIn(ctx, envQ, basicTable) {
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
				return "主机仍有在途运维作业，无法退役", nil
			}
		}
		for _, saltCheck := range []struct {
			table  string
			states []string
		}{
			{store.LegacyTablePrefix + "salt_op_targets", []string{"ready", "submitting", "accepted"}},
			{store.LegacyTablePrefix + "salt_file_targets", []string{"ready", "submitting", "accepted", "checking"}},
		} {
			if !tableExistsIn(ctx, envQ, saltCheck.table) {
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
				return "主机仍有在途 Salt 作业，无法退役", nil
			}
		}
	}
	return "", nil
}

// TransitionHostLifecycleTx transitions a CMDB host asset's lifecycle state and enforces
// retirement guards & cross-table synchronization with nodes and legacy inventory_assets.
func TransitionHostLifecycleTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor, hostID, nextStatus, reason string) (doc, error) {
	status := NormalizeHostLifecycle(nextStatus)
	if status == "" {
		return nil, &httpx.ReleaseError{Status: 422, Message: "无效的主机生命周期状态，可选 planned、active、maintenance 或 retired"}
	}
	var raw []byte
	err := envTx.QueryRowContext(ctx, `SELECT payload FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND id=$3 FOR UPDATE`,
		hostKind, app, hostID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &httpx.ReleaseError{Status: 404, Message: "主机资产不存在"}
	}
	if err != nil {
		return nil, err
	}
	var host doc
	if err = json.Unmarshal(raw, &host); err != nil {
		return nil, err
	}
	current := NormalizeHostLifecycle(host.str("lifecycle_status"))
	if IsHostDocRetired(host) {
		return nil, httpx.ReleaseConflict("已退役主机不可恢复或再次变更生命周期")
	}
	if status == HostLifecycleRetired {
		reason = strings.TrimSpace(reason)
		if !httpx.ChangeReason(reason) {
			return nil, &httpx.ReleaseError{Status: 422, Message: "主机退役必须填写原因"}
		}
		blockReason, err := CheckHostRetirableTx(ctx, controlTx, envTx, project, app, host)
		if err != nil {
			return nil, err
		}
		if blockReason != "" {
			return nil, httpx.ReleaseConflict(blockReason)
		}
		now := time.Now().UTC()
		host["lifecycle_status"] = HostLifecycleRetired
		host["retired_at"] = now.Format(time.RFC3339)
		host["retired_by"] = actor
		host["retire_reason"] = reason
		host["revision"] = hostRevision(host) + 1
		assetChanges(host, actor, false)
		if err = persist(ctx, envTx, hostKind, host, true); err != nil {
			return nil, err
		}
		// Mark any linked Go Agent node as retired so releases, exec, and enrollment immediately block it.
		nodeID := host.str("go_node_id")
		hostName, hostIP := host.str("host_name"), host.str("host_innerip")
		if _, err = controlTx.ExecContext(ctx, `UPDATE nodes SET retired_at=COALESCE(retired_at, now())
			WHERE project_id=$1 AND (
				($2<>'' AND id=$2)
				OR host_asset_id=$3
				OR ($4<>'' AND name=$4 AND ($5='' OR address=$5))
			)`, project, nodeID, hostID, hostName, hostIP); err != nil {
			return nil, err
		}
		// Keep legacy inventory_assets synchronized if a mirrored row exists.
		nativeAssetID := host.str("native_asset_id")
		if _, err = controlTx.ExecContext(ctx, `UPDATE inventory_assets SET retired_at=COALESCE(retired_at, now()), revision=revision+1
			WHERE project_id=$1 AND retired_at IS NULL AND (
				id=$2 OR ($3<>'' AND id=$3) OR ($4<>'' AND node_id=$4)
			)`, project, hostID, nativeAssetID, nodeID); err != nil {
			return nil, err
		}
		if err = audit.Record(ctx, controlTx, project, actor, "cmdb.host.retire", hostID); err != nil {
			return nil, err
		}
		return host, nil
	}
	if current == status {
		return host, nil
	}
	host["lifecycle_status"] = status
	host["revision"] = hostRevision(host) + 1
	assetChanges(host, actor, false)
	if err = persist(ctx, envTx, hostKind, host, true); err != nil {
		return nil, err
	}
	if err = audit.Record(ctx, controlTx, project, actor, "cmdb.host.lifecycle."+status, hostID); err != nil {
		return nil, err
	}
	return host, nil
}

// BackfillHostExecutionChannelsTx backfills 1:1 Go Agent node links and Salt Minion
// channel fields onto CMDB host assets and sets nodes.host_asset_id (方案 6.1).
func BackfillHostExecutionChannelsTx(ctx context.Context, controlTx, envTx *sql.Tx, project, app, actor string) (linkedGo int, linkedSalt int, err error) {
	if actor == "" {
		actor = "system-migration"
	}
	p := where(hostKind)
	p.match("appid", app)
	hosts, err := many(ctx, envTx, p, "seq", searchLimit, 0)
	if err != nil {
		return 0, 0, err
	}
	byID := make(map[string]doc, len(hosts))
	byNodeID := make(map[string]doc, len(hosts))
	byNameIP := make(map[[2]string][]doc, len(hosts))
	byName := make(map[string][]doc, len(hosts))
	dirty := make(map[string]bool, len(hosts))

	registerHost := func(h doc) {
		id := h.str("id")
		byID[id] = h
		if nid := h.str("go_node_id"); nid != "" {
			byNodeID[nid] = h
		}
		key := [2]string{strings.ToLower(h.str("host_name")), strings.TrimSpace(h.str("host_innerip"))}
		byNameIP[key] = append(byNameIP[key], h)
		byName[strings.ToLower(h.str("host_name"))] = append(byName[strings.ToLower(h.str("host_name"))], h)
	}
	for _, h := range hosts {
		if h.str("lifecycle_status") == "" {
			h["lifecycle_status"] = HostLifecycleActive
			dirty[h.str("id")] = true
		}
		registerHost(h)
	}

	// Load latest enrollment asset binding per node_id.
	enrollAssetByNode := map[string]string{}
	if tableExistsIn(ctx, controlTx, "relay_node_enrollments") {
		rows, err := controlTx.QueryContext(ctx, `SELECT DISTINCT ON (node_id) node_id, cmdb_asset
			FROM relay_node_enrollments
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
		FROM nodes WHERE project_id=$1 ORDER BY id`, project)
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
		var host doc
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
		hostID := host.str("id")
		if host.str("go_node_id") != nr.id || host.str("go_node_environment") != nr.env {
			host["go_node_id"] = nr.id
			host["go_node_environment"] = nr.env
			host["channel_type"] = computeHostChannelType(host)
			dirty[hostID] = true
			linkedGo++
		}
		if nr.retiredAt.Valid && !IsHostDocRetired(host) {
			host["lifecycle_status"] = HostLifecycleRetired
			host["retired_at"] = nr.retiredAt.Time.UTC().Format(time.RFC3339)
			dirty[hostID] = true
		} else if IsHostDocRetired(host) && !nr.retiredAt.Valid {
			if _, err = controlTx.ExecContext(ctx, `UPDATE nodes SET retired_at=now() WHERE id=$1`, nr.id); err != nil {
				return 0, 0, err
			}
		}
		if nr.hostAssetID != hostID {
			if _, err = controlTx.ExecContext(ctx, `UPDATE nodes SET host_asset_id=$2 WHERE id=$1`, nr.id, hostID); err != nil {
				return 0, 0, err
			}
		}
	}

	// 2. Write Salt minion bindings onto CMDB host execution channel fields.
	saltTable := store.LegacyTablePrefix + "salt_minion_bindings"
	if tableExistsIn(ctx, envTx, saltTable) {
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
			if hostInt64(host["salt_master_id"]) != sr.masterID || host.str("salt_minion_id") != sr.minionID {
				host["salt_master_id"] = sr.masterID
				host["salt_minion_id"] = sr.minionID
				host["channel_type"] = computeHostChannelType(host)
				dirty[host.str("id")] = true
				linkedSalt++
			}
		}
	}

	// Ensure every host has normalized channel_type and persist modified rows.
	for _, h := range hosts {
		wantCh := computeHostChannelType(h)
		if h.str("channel_type") != wantCh {
			h["channel_type"] = wantCh
			dirty[h.str("id")] = true
		}
		if dirty[h.str("id")] {
			assetChanges(h, actor, false)
			if err = persist(ctx, envTx, hostKind, h, true); err != nil {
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
	now := stamp()

	// 1. Migrate inventory_models -> CMDB models + modelcolumns (preserving required + type).
	modelUniqueByNativeID := map[string]string{}
	modelNameByNativeID := map[string]string{}
	mRows, err := controlTx.QueryContext(ctx, `SELECT id, name, fields FROM inventory_models WHERE project_id=$1 ORDER BY id`, project)
	if err != nil {
		return nil, err
	}
	type nativeModelRow struct {
		id, name string
		fields   []invField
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

		p := where(models)
		p.match("appid", app)
		p.match("uniqueId", uid)
		existing, err := first(ctx, envTx, p)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			modelDoc := doc{
				"id":              newID(false),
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
			if err = persist(ctx, envTx, models, modelDoc, true); err != nil {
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
			cp := where(columns)
			cp.match("appid", app)
			cp.match("uniqueId", uid)
			cp.match("propertyId", f.Key)
			existingCol, err := first(ctx, envTx, cp)
			if err != nil {
				return nil, err
			}
			if existingCol == nil {
				colDoc := doc{
					"id":              newID(false),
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
				if err = persist(ctx, envTx, columns, colDoc, true); err != nil {
					return nil, err
				}
				report.MigratedColumns++
			}
		}
	}

	// 2. Migrate inventory_groups -> CMDB business topology & master data resource groups.
	gRows, err := controlTx.QueryContext(ctx, `SELECT id, tree, coalesce(parent_id,''), name, revision FROM inventory_groups WHERE project_id=$1 ORDER BY id`, project)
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
			bp := where(instanceKind(bizModel))
			bp.match("appid", app)
			bp.match("inst_id", g.id)
			existing, err := first(ctx, envTx, bp)
			if err != nil {
				return nil, err
			}
			if existing == nil {
				nodeDoc := doc{
					"id":                g.id,
					"inst_id":           g.id,
					"model_id":          bizModel,
					"obj_id":            bizModel,
					"inst_name":         builtinInstanceNames[bizModel],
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
				if err = persist(ctx, envTx, instanceKind(bizModel), nodeDoc, true); err != nil {
					return nil, err
				}
				report.MigratedBizNodes++
			}
			if depth == 0 {
				cp := where(bizCatalog)
				cp.match("appid", app)
				cp.match("instId", g.id)
				if ex, err := first(ctx, envTx, cp); err == nil && ex == nil {
					_ = persist(ctx, envTx, bizCatalog, doc{
						"id":              newID(true),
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
		} else if g.tree == "resource" && masterDataTableExists(ctx, envTx) {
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
			if err = envTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy_config_center_docs WHERE kind=$1 AND id=$2)`, masterDataKind, g.id).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				metaDoc := doc{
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
					"sourceObj":        doc{"data": g.id, "nativeGroupId": g.id},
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
				if _, err = envTx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3::jsonb) ON CONFLICT (kind,id) DO NOTHING`, masterDataKind, g.id, string(raw)); err != nil {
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
		FROM inventory_assets a
		LEFT JOIN nodes n ON (n.project_id, n.id) = (a.project_id, a.node_id)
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
		if _, err = controlTx.ExecContext(ctx, `UPDATE inventory_requests SET asset_name=$3 WHERE project_id=$1 AND asset_id=$2 AND asset_name=''`,
			project, ar.id, ar.name); err != nil {
			return nil, err
		}

		lifecycle := HostLifecycleActive
		retiredAtStr := ""
		if ar.retiredAt.Valid {
			lifecycle = HostLifecycleRetired
			retiredAtStr = ar.retiredAt.Time.UTC().Format(time.RFC3339)
		}

		attrIP := strings.TrimSpace(javaValue(ar.attrs["host_innerip"]))
		if attrIP == "" {
			attrIP = strings.TrimSpace(javaValue(ar.attrs["ip"]))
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
			var existing doc
			pByNative := where(hostKind)
			pByNative.match("appid", app)
			pByNative.add("(id=? OR payload->>'native_asset_id'=?)", ar.id)
			existing, err = first(ctx, envTx, pByNative)
			if err != nil {
				return nil, err
			}
			if existing == nil && ar.nodeID != "" {
				pByNode := where(hostKind)
				pByNode.match("appid", app)
				pByNode.match("go_node_id", ar.nodeID)
				existing, err = first(ctx, envTx, pByNode)
				if err != nil {
					return nil, err
				}
			}
			if existing == nil && (hostName != "" || hostIP != "") {
				existing, err = findHostMatch(ctx, envTx, app, hostName, hostIP)
				if err != nil {
					return nil, err
				}
			}
			created := existing == nil
			hostDoc := existing
			if created {
				hostDoc = doc{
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
			if hostDoc.str("group_id") == "" && ar.resGroup != "" {
				hostDoc["group_id"] = ar.resGroup
			}
			if hostDoc.str("lifecycle_status") == "" || lifecycle == HostLifecycleRetired {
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
				if _, err = controlTx.ExecContext(ctx, `UPDATE nodes SET host_asset_id=$2, retired_at=COALESCE(retired_at,$3) WHERE id=$1`,
					ar.nodeID, hostDoc.str("id"), ar.retiredAt); err != nil {
					return nil, err
				}
			}
			hostDoc["channel_type"] = computeHostChannelType(hostDoc)
			if len(ar.attrs) > 0 {
				hostDoc["native_attrs"] = ar.attrs
				for k, v := range ar.attrs {
					if _, exists := hostDoc[k]; !exists {
						hostDoc[k] = v
					}
				}
			}
			_ = normalizeHostMasterDataRefs(ctx, envTx, app, hostDoc)
			assetChanges(hostDoc, actor, created)
			if err = persist(ctx, envTx, hostKind, hostDoc, true); err != nil {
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
			kind := instanceKind(uid)
			existing, err := byID(ctx, envTx, kind, ar.id)
			if err != nil {
				return nil, err
			}
			created := existing == nil
			instDoc := existing
			if created {
				instDoc = doc{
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
			assetChanges(instDoc, actor, created)
			if err = persist(ctx, envTx, kind, instDoc, true); err != nil {
				return nil, err
			}
			if created {
				report.MigratedInstances++
			}
		}
	}

	// 4. Migrate inventory_history -> audit_events (idempotent via unique marker in target).
	hRows, err := controlTx.QueryContext(ctx, `SELECT seq, object_id, actor, action, reason, revision, at
		FROM inventory_history WHERE project_id=$1 ORDER BY seq ASC`, project)
	if err != nil {
		return nil, err
	}
	type histRow struct {
		seq                      int64
		objectID, actor, action  string
		reason                   string
		revision                 int
		at                       time.Time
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
		auditAction := "inventory." + hr.action
		auditTarget := fmt.Sprintf("inventory:%s#seq=%d rev=%d %s", hr.objectID, hr.seq, hr.revision, hr.reason)
		var exists bool
		if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM audit_events WHERE project_id=$1 AND action=$2 AND target=$3
		)`, project, auditAction, auditTarget).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			if _, err = controlTx.ExecContext(ctx, `INSERT INTO audit_events(project_id, actor, action, target, created_at)
				VALUES($1,$2,$3,$4,$5)`, project, hr.actor, auditAction, auditTarget, hr.at); err != nil {
				return nil, err
			}
			report.MigratedHistories++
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
	ID                string         `json:"id"`
	HostName          string         `json:"hostName"`
	Address           string         `json:"address"`
	LifecycleStatus   string         `json:"lifecycleStatus"`
	RetiredAt         string         `json:"retiredAt,omitempty"`
	RetireReason      string         `json:"retireReason,omitempty"`
	Revision          int            `json:"revision"`
	ChannelType       string         `json:"channelType"`
	GoNodeID          string         `json:"goNodeId,omitempty"`
	GoNodeEnvironment string         `json:"goNodeEnvironment,omitempty"`
	GoNodeOnline      bool           `json:"goNodeOnline"`
	SaltMasterID      int64          `json:"saltMasterId,omitempty"`
	SaltMinionID      string         `json:"saltMinionId,omitempty"`
	EnterpriseID      string         `json:"enterpriseId,omitempty"`
	RegionID          string         `json:"regionId,omitempty"`
	RegionCode        string         `json:"regionCode,omitempty"`
	RegionName        string         `json:"regionName,omitempty"`
	SecurityZoneID    string         `json:"securityZoneId,omitempty"`
	SecurityZoneName  string         `json:"securityZoneName,omitempty"`
	BusinessGroup     string         `json:"businessGroup,omitempty"`
	TopologyNode      string         `json:"topologyNode,omitempty"`
	OSInfo            string         `json:"osInfo,omitempty"`
	Arch              string         `json:"arch,omitempty"`
	CPU               int64          `json:"cpu,omitempty"`
	MemoryBytes       int64          `json:"memoryBytes,omitempty"`
	NativeAssetID     string         `json:"nativeAssetId,omitempty"`
	ActiveRequest     *HostReqView   `json:"activeRequest,omitempty"`
	FieldSources      map[string]any `json:"fieldSources,omitempty"`
}

// HostReqView represents a resource request attached to a host asset.
type HostReqView struct {
	ID            string    `json:"id"`
	AssetID       string    `json:"assetId"`
	AssetName     string    `json:"assetName"`
	Requester     string    `json:"requester"`
	RequesterName string    `json:"requesterName"`
	Purpose       string    `json:"purpose"`
	State         string    `json:"state"`
	Revision      int       `json:"revision"`
	Reason        string    `json:"reason"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

func (s *NativeService) registerHostAssetRoutes(m *http.ServeMux) {
	const p = "/environments/{project}/hosts"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: iam.PermCMDBAssetRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleListHosts)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p, Permission: iam.PermCMDBAssetWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.handleCreateHost)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/{hostId}", Permission: iam.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId"}, s.handleGetHost)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/{hostId}/lifecycle", Permission: iam.PermCMDBAssetWrite, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId"}, s.handleHostLifecycle)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/{hostId}/requests", Permission: iam.PermCMDBAssetRead, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId"}, s.handleListHostRequests)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/{hostId}/requests", Permission: iam.PermCMDBRequestCreate, Scope: httpx.ScopeResource, EnvParam: "project", ScopeParam: "hostId"}, s.handleCreateHostRequest)
}

func (s *NativeService) buildHostAssetViews(ctx context.Context, project, app string, envQ reader, hosts []doc) ([]HostAssetView, error) {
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
		(disabled_at IS NULL AND retired_at IS NULL AND last_seen >= statement_timestamp() - interval '2 minutes'),
		(retired_at IS NOT NULL)
		FROM nodes WHERE project_id=$1`, project); err == nil {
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
		rows.Close()
	}

	// Load live Salt bindings for app.
	type saltLive struct {
		masterID int64
		minionID string
	}
	saltByAsset := map[string]saltLive{}
	saltTable := store.LegacyTablePrefix + "salt_minion_bindings"
	if tableExistsIn(ctx, envQ, saltTable) {
		if rows, err := envQ.QueryContext(ctx, `SELECT asset_id, master_id, minion_id FROM `+saltTable+` WHERE app_id=$1`, app); err == nil {
			for rows.Next() {
				var aid, mid string
				var masterID int64
				if err = rows.Scan(&aid, &masterID, &mid); err == nil {
					saltByAsset[aid] = saltLive{masterID: masterID, minionID: mid}
				}
			}
			rows.Close()
		}
	}

	// Load master data lookup map.
	masterByID := map[string]MasterDataNode{}
	if nodes, err := readMasterDataNodes(ctx, envQ, app); err == nil {
		for _, n := range nodes {
			masterByID[n.SourceID] = n
		}
	}

	// Load active (requested/assigned) resource requests for project.
	reqByAsset := map[string]*HostReqView{}
	if rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.asset_id, COALESCE(NULLIF(r.asset_name,''), r.asset_id),
		r.requester, COALESCE(u.name, r.requester), r.purpose, r.state, r.revision, r.reason, r.created_at, r.updated_at
		FROM inventory_requests r LEFT JOIN users u ON u.id=r.requester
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
		rows.Close()
	}

	views := make([]HostAssetView, 0, len(hosts))
	for _, h := range hosts {
		id := h.str("id")
		v := HostAssetView{
			ID:                id,
			HostName:          h.str("host_name"),
			Address:           h.str("host_innerip"),
			LifecycleStatus:   NormalizeHostLifecycle(h.str("lifecycle_status")),
			RetiredAt:         h.str("retired_at"),
			RetireReason:      h.str("retire_reason"),
			Revision:          hostRevision(h),
			GoNodeID:          h.str("go_node_id"),
			GoNodeEnvironment: h.str("go_node_environment"),
			SaltMasterID:      hostInt64(h["salt_master_id"]),
			SaltMinionID:      h.str("salt_minion_id"),
			EnterpriseID:      h.str("enterprise_id"),
			RegionID:          h.str("region_id"),
			RegionCode:        h.str("region_code"),
			RegionName:        h.str("region_name"),
			SecurityZoneID:    h.str("security_area_id"),
			SecurityZoneName:  h.str("group_name"),
			BusinessGroup:     h.str("business_group"),
			TopologyNode:      h.str("topology_node"),
			OSInfo:            h.str("os_info"),
			Arch:              h.str("uname"),
			CPU:               hostInt64(h["cpu"]),
			MemoryBytes:       hostInt64(h["memory_size"]),
			NativeAssetID:     h.str("native_asset_id"),
		}
		if v.SecurityZoneID == "" {
			v.SecurityZoneID = h.str("group_id")
		}
		if v.SecurityZoneID == "" {
			v.SecurityZoneID = h.str("security_area")
		}
		if src, ok := h[fieldSourcesKey].(map[string]any); ok {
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
				v.LifecycleStatus = HostLifecycleRetired
			}
		}
		// Enrich Salt live state.
		if sl, ok := saltByAsset[id]; ok {
			v.SaltMasterID = sl.masterID
			v.SaltMinionID = sl.minionID
		}
		switch {
		case v.GoNodeID != "":
			v.ChannelType = HostChannelAgent
		case v.SaltMasterID > 0 && v.SaltMinionID != "":
			v.ChannelType = HostChannelSalt
		default:
			v.ChannelType = HostChannelNone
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
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	p := where(hostKind)
	p.match("appid", appID)
	hosts, err := many(ctx, hostDB, p, "(payload->>'last_updated_date') DESC NULLS LAST, seq", searchLimit, 0)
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
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	host, err := hostRecord(ctx, hostDB, appID, hostID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, 404, "主机资产不存在")
		return
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []doc{host})
	if err != nil || len(views) == 0 {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, views[0])
}

type createHostInput struct {
	HostName        string            `json:"hostName"`
	Address         string            `json:"address"`
	LifecycleStatus string            `json:"lifecycleStatus,omitempty"`
	RegionID        string            `json:"regionId,omitempty"`
	SecurityZoneID  string            `json:"securityZoneId,omitempty"`
	BusinessGroup   string            `json:"businessGroup,omitempty"`
	Description     string            `json:"description,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
}

func (s *NativeService) handleCreateHost(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in createHostInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	lifecycle := NormalizeHostLifecycle(in.LifecycleStatus)
	if lifecycle == "" || lifecycle == HostLifecycleRetired {
		httpx.Fail(w, 422, "新建主机的生命周期状态只能为 planned、active 或 maintenance")
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	hostDB, appID, err := s.resolveHostDB(ctx, project)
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
	if err = catalogLock(ctx, tx, appID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	payload := doc{
		"host_name":        strings.TrimSpace(in.HostName),
		"host_innerip":     strings.TrimSpace(in.Address),
		"lifecycle_status": lifecycle,
		"channel_type":     HostChannelNone,
		"revision":         1,
	}
	if in.RegionID != "" {
		node, err := resolveMasterDataNode(ctx, tx, appID, "m_region", in.RegionID)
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
			hasRegions, _ := hasMasterDataLevel(ctx, tx, appID, "m_region")
			if hasRegions {
				httpx.Fail(w, 422, "区域在基础数据中不存在")
				return
			}
			payload["region_code"] = in.RegionID
		}
	}
	if in.SecurityZoneID != "" {
		node, err := resolveMasterDataNode(ctx, tx, appID, "m_security_area", in.SecurityZoneID)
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
				if reg, _ := resolveMasterDataNode(ctx, tx, appID, "m_region", node.RegionID); reg != nil {
					payload["region_id"] = reg.SourceID
					payload["region_code"] = reg.Code
					payload["region_name"] = reg.SourceName
				}
			}
			if node.EnterpriseID != "" && payload["enterprise_id"] == nil {
				payload["enterprise_id"] = node.EnterpriseID
			}
		} else {
			hasAreas, _ := hasMasterDataLevel(ctx, tx, appID, "m_security_area")
			if hasAreas {
				httpx.Fail(w, 422, "安全域在基础数据中不存在")
				return
			}
			payload["group_id"] = in.SecurityZoneID
			payload["security_area"] = in.SecurityZoneID
		}
	}
	if in.BusinessGroup != "" {
		payload["business_group"] = strings.TrimSpace(in.BusinessGroup)
	}
	if in.Description != "" {
		payload["description"] = strings.TrimSpace(in.Description)
	}
	if len(in.Labels) > 0 {
		lbls := map[string]any{}
		for k, v := range in.Labels {
			lbls[k] = v
		}
		payload["labels"] = lbls
	}
	created, err := saveManagedHostWithSource(ctx, tx, project, appID, actor.ID, payload, FieldSourceManual)
	if err != nil {
		if IsBusinessError(err) {
			httpx.Fail(w, 422, err.Error())
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if aTx, err := s.DB.BeginTx(ctx, nil); err == nil {
		_ = audit.Record(ctx, aTx, project, actor.ID, "cmdb.host.create", created.str("id"))
		_ = aTx.Commit()
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []doc{created})
	if err != nil || len(views) == 0 {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, views[0])
}

type hostLifecycleInput struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (s *NativeService) handleHostLifecycle(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in hostLifecycleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	ctx, project, hostID := r.Context(), r.PathValue("project"), r.PathValue("hostId")
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	controlTx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer controlTx.Rollback()
	envTx := controlTx
	separateEnvTx := hostDB != s.DB
	if separateEnvTx {
		envTx, err = hostDB.BeginTx(ctx, nil)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer envTx.Rollback()
	}
	if err = catalogLock(ctx, envTx, appID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	updated, err := TransitionHostLifecycleTx(ctx, controlTx, envTx, project, appID, actor.ID, hostID, in.Status, in.Reason)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if separateEnvTx {
		if err = envTx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err = controlTx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	views, err := s.buildHostAssetViews(ctx, project, appID, hostDB, []doc{updated})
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
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	host, err := hostRecord(ctx, hostDB, appID, hostID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, 404, "主机资产不存在")
		return
	}
	ids := []string{hostID}
	if nid := host.str("native_asset_id"); nid != "" && nid != hostID {
		ids = append(ids, nid)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.asset_id, COALESCE(NULLIF(r.asset_name,''), $3),
		r.requester, COALESCE(u.name, r.requester), r.purpose, r.state, r.revision, r.reason, r.created_at, r.updated_at
		FROM inventory_requests r LEFT JOIN users u ON u.id=r.requester
		WHERE r.project_id=$1 AND r.asset_id=ANY($2::text[])
		ORDER BY r.updated_at DESC, r.id`, project, pq.Array(ids), host.str("host_name"))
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

type createHostRequestInput struct {
	Purpose string `json:"purpose"`
	Reason  string `json:"reason"`
}

func (s *NativeService) handleCreateHostRequest(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in createHostRequestInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	purpose := strings.TrimSpace(in.Purpose)
	if purpose == "" {
		purpose = strings.TrimSpace(in.Reason)
	}
	if !httpx.ChangeReason(purpose) {
		httpx.Fail(w, 422, "请填写资源申请用途或依据")
		return
	}
	ctx, project, hostID := r.Context(), r.PathValue("project"), r.PathValue("hostId")
	hostDB, appID, err := s.resolveHostDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	host, err := hostRecord(ctx, hostDB, appID, hostID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, 404, "主机资产不存在")
		return
	}
	if IsHostDocRetired(host) {
		httpx.Fail(w, 409, "已退役主机不能提交资源申请")
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, project); err != nil {
		httpx.InternalError(w, err)
		return
	}
	reqID := store.UID()
	var rv HostReqView
	err = tx.QueryRowContext(ctx, `INSERT INTO inventory_requests(project_id, id, asset_id, asset_name, requester, purpose, state, actor, reason)
		VALUES($1,$2,$3,$4,$5,$6,'requested',$5,$6)
		RETURNING id, asset_id, asset_name, requester, purpose, state, revision, reason, created_at, updated_at`,
		project, reqID, hostID, host.str("host_name"), actor.ID, purpose).Scan(
		&rv.ID, &rv.AssetID, &rv.AssetName, &rv.Requester, &rv.Purpose, &rv.State, &rv.Revision, &rv.Reason, &rv.CreatedAt, &rv.UpdatedAt)
	if err != nil {
		inventoryError(w, err)
		return
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO inventory_history(project_id,object_id,actor,action,reason,revision) VALUES($1,$2,$3,'request.create',$4,1)`,
		project, reqID, actor.ID, purpose); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = audit.Record(ctx, tx, project, actor.ID, "cmdb.host.request.create", reqID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	rv.RequesterName = actor.Name
	httpx.WriteJSON(w, 201, rv)
}
