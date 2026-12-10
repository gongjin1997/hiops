package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/node/salt"
	"hiops/internal/store"
	"net/http"
	"strconv"
)

type saltPresenceTarget struct {
	selector      string
	binding, rule *string
}

// Resolve the entire request before contacting a master. A caller may observe
// only a destination with a current file rule for that exact asset and grant.
func (a originalAgentAPI) readSaltFilePresence(r *http.Request, scope saltScope, targets []saltPresenceTarget, destination string) ([]registeredSaltFile, error) {
	tx, err := a.saltFileTx(r)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s := a.server
	found := make([]registeredSaltFile, 0, len(targets))
	assets := make(map[string]bool)
	err = s.withSaltFileTables(r.Context(), tx, func(control string) error {
		for _, requested := range targets {
			file, err := s.resolveSaltFileDestination(r.Context(), tx, control, scope, requested, destination)
			if err != nil {
				return err
			}
			if assets[file.AssetID] {
				return &releaseError{Status: 422, Message: "文件查询目标重复"}
			}
			assets[file.AssetID] = true
			found = append(found, file)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, tx.Commit()
}

func (s *Service) resolveSaltFileDestination(ctx context.Context, tx *sql.Tx, control string, scope saltScope, request saltPresenceTarget, destination string) (registeredSaltFile, error) {
	if !validSaltSelector(request.selector) {
		return registeredSaltFile{}, &releaseError{Status: 422, Message: "操作需要确切的已登记主机"}
	}
	items, err := salt.SaltTargets(ctx, tx, control, s.legacyProject(), s.legacyAppID(), request.selector)
	if errors.Is(err, salt.ErrSaltTargetAmbiguous) {
		return registeredSaltFile{}, &releaseError{Status: 409, Message: "主机的 Salt 归属不唯一"}
	}
	if err != nil {
		return registeredSaltFile{}, err
	}
	if len(items) != 1 {
		return registeredSaltFile{}, &releaseError{Status: 403, Message: "主机没有当前应用的有效 Salt 归属"}
	}
	target := items[0]
	if revision, ok := scope.External[target.Grant]; !ok || revision != target.Master.Revision {
		return registeredSaltFile{}, &releaseError{Status: 403, Message: "目标主机不属于当前票据"}
	}
	if request.binding != nil && *request.binding != target.Grant {
		return registeredSaltFile{}, &releaseError{Status: 409, Message: "页面中的主机归属已变更"}
	}
	return saltPresenceRule(ctx, tx, s.legacyAppID(), target, destination, request.rule)
}

func saltPresenceRule(ctx context.Context, tx *sql.Tx, app string, target salt.SaltTarget, destination string, expected *string) (registeredSaltFile, error) {
	file := registeredSaltFile{SaltTarget: target}
	var source string
	err := tx.QueryRowContext(ctx, `SELECT source,sha256,rule_version::text FROM `+store.LegacyTablePrefix+`salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND destination=$3 AND grant_id=$4 AND master_revision=$5
 AND ($6::text IS NULL OR rule_version::text=$6) ORDER BY rule_version LIMIT 1 FOR SHARE`,
		app, target.AssetID, destination, target.Grant, target.Master.Revision, expected).Scan(&source, &file.digest, &file.rule)
	if errors.Is(err, sql.ErrNoRows) {
		if expected != nil {
			return file, &releaseError{Status: 409, Message: "文件规则版本已变更"}
		}
		return file, &releaseError{Status: 403, Message: "此主机未登记该文件目标"}
	}
	if err != nil {
		return file, err
	}
	if !salt.ValidSaltFileRule(source, destination, file.digest) {
		return file, &releaseError{Status: 403, Message: "当前登记的文件目标无效"}
	}
	return file, nil
}

func saltLocalFileTargets(in saltActionInput, argCount int) ([]saltPresenceTarget, error) {
	names, err := originalSaltTargets(in.Targets)
	if err != nil {
		return nil, err
	}
	if in.Client != "" && in.Client != "local" || len(in.Args) != argCount || len(in.TargetIPs) != 0 || (len(names) != 1 && (in.ExpectedRule != nil || in.ExpectedBinding != nil)) {
		return nil, &releaseError{Status: 422, Message: "文件操作需要 local、确切主机和已登记的路径参数"}
	}
	targets := make([]saltPresenceTarget, len(names))
	for i, name := range names {
		targets[i] = saltPresenceTarget{name, in.ExpectedBinding, in.ExpectedRule}
	}
	return targets, nil
}

func (a originalAgentAPI) saltFilePresence(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	targets, err := saltLocalFileTargets(in, 1)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	destination := in.Args[0]
	before, err := a.readSaltFilePresence(r, scope, targets, destination)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	values := portalInput{}
	failed := false
	for i := range before {
		file := &before[i]
		targets[i] = saltPresenceTarget{file.Name, &file.Grant, &file.rule}
		if ctx.Err() != nil {
			failed = true
			continue
		}
		// Earlier network requests may have allowed a later registration to
		// change. Recheck it immediately before using its master.
		if i > 0 {
			if _, err := a.readSaltFilePresence(r, scope, targets[i:i+1], destination); err != nil {
				originalAgentFailure(w, err)
				return
			}
		}
		exists, err := a.salt.RegisteredFileExists(ctx, file.SaltTarget, destination)
		if err != nil {
			failed = true
			continue
		}
		// The original Salt adapter renders successful Minion booleans as strings.
		values[file.Name] = strconv.FormatBool(exists)
	}
	// The final transaction holds all current grant and rule rows together.
	if _, err := a.readSaltFilePresence(r, scope, targets, destination); err != nil {
		originalAgentFailure(w, err)
		return
	}
	writeSaltFileValues(w, values, failed, "部分已登记文件状态未确认")
	if !failed {
		a.server.recordLegacyAudit(r, "legacy.salt.file.exists", strconv.Itoa(len(values)))
	}
}

func writeSaltFileValues(w http.ResponseWriter, values portalInput, failed bool, message string) {
	w.Header().Set("Cache-Control", "no-store")
	data := []portalInput{values}
	if failed {
		out := originalAgentEnvelope(http.StatusBadGateway, data, message)
		out["return"] = data
		writeJSON(w, http.StatusBadGateway, out)
		return
	}
	writeJSON(w, http.StatusOK, portalInput{"return": data})
}
