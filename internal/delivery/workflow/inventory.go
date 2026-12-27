package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/execution"
)

// A receipt transaction can finish a whole rolling step. All of its
// successful installs share the project's frozen parameter snapshot.
// A removal must observe the earlier writes and archive its own source.
func (s *Service) recordPlanInventoryTx(ctx context.Context, tx *sql.Tx, proj Project, changes []planChange) error {
	if s.SiteService == nil {
		return nil
	}
	var entries []site.LiveInventoryEntry
	var paramHash string
	for _, c := range changes {
		it := c.item
		if (c.status != execution.StatusSucceeded && c.status != execution.StatusSucceededWithWarnings) || it.Action == ActionSkip || it.Action == ActionCheck {
			continue
		}
		if it.Action == ActionRemove {
			if err := s.SiteService.RecordExecutionSuccessBatchTx(ctx, tx, entries); err != nil {
				return err
			}
			entries = entries[:0]
			if err := lockSourceTx(ctx, tx, proj, *it, it.ToVersionID, it.ArtifactDigest); err != nil {
				return err
			}
			if err := s.SiteService.DeleteLiveInventoryWithAuditTx(ctx, tx, proj.EnvID, it.ServiceName, it.TargetKey, proj.ExecutionRunID, "卸载脚本执行成功并下线实例", "system"); err != nil {
				return err
			}
			continue
		}
		if paramHash == "" {
			var err error
			paramHash, err = inventoryParamDigest(ctx, tx, proj)
			if err != nil {
				return err
			}
		}
		entry, err := c.inventoryEntryTx(ctx, tx, proj, paramHash)
		if err != nil {
			return err
		}
		if entries == nil {
			entries = make([]site.LiveInventoryEntry, 0, len(changes))
		}
		entries = append(entries, entry)
	}
	return s.SiteService.RecordExecutionSuccessBatchTx(ctx, tx, entries)
}

func (c planChange) inventoryEntryTx(ctx context.Context, tx *sql.Tx, proj Project, paramHash string) (site.LiveInventoryEntry, error) {
	it, step, target := *c.item, c.receipt.step, c.receipt.target
	runningReplicas := it.Replicas
	runningSpec := it.Spec
	artifactDigest := it.ArtifactDigest
	if isDatabaseRollback(it) {
		var input struct {
			RollbackChain []SQLRollbackStep `json:"rollbackChain"`
		}
		if err := json.Unmarshal(step.Input, &input); err != nil {
			return site.LiveInventoryEntry{}, err
		}
		if len(input.RollbackChain) == 0 || rollbackDigest(input.RollbackChain) != it.ArtifactDigest {
			return site.LiveInventoryEntry{}, staleSource(it, "无法确认数据库回退结果")
		}
		first := input.RollbackChain[0]
		if err := lockSourceTx(ctx, tx, proj, it, first.VersionID, first.ArtifactDigest); err != nil {
			return site.LiveInventoryEntry{}, err
		}
		artifactDigest = input.RollbackChain[len(input.RollbackChain)-1].TargetArtifactDigest
	}
	if it.TargetKind == "container" {
		if strings.TrimSpace(it.RenderDigest) != "" {
			artifactDigest = it.RenderDigest
		}
		if len(target.Output) > 0 {
			var parsed struct {
				RenderDigest string `json:"renderDigest"`
				LiveWorkload *struct {
					ReadyReplicas int               `json:"readyReplicas"`
					RunningSpec   map[string]string `json:"runningSpec"`
				} `json:"liveWorkload"`
			}
			if json.Unmarshal(target.Output, &parsed) == nil {
				if strings.TrimSpace(parsed.RenderDigest) != "" {
					artifactDigest = strings.TrimSpace(parsed.RenderDigest)
				}
				if parsed.LiveWorkload != nil {
					if parsed.LiveWorkload.ReadyReplicas > 0 {
						runningReplicas = parsed.LiveWorkload.ReadyReplicas
					}
					if len(parsed.LiveWorkload.RunningSpec) > 0 {
						runningSpec = parsed.LiveWorkload.RunningSpec
					}
				}
			}
		}
	}
	return site.LiveInventoryEntry{
		EnvID:               proj.EnvID,
		ServiceName:         it.ServiceName,
		TargetKey:           it.TargetKey,
		TargetKind:          it.TargetKind,
		Product:             proj.Product,
		Version:             it.ToVersion,
		VersionID:           it.ToVersionID,
		TemplateRef:         it.TemplateRef,
		TemplateVersion:     it.TemplateVersion,
		ArtifactDigest:      artifactDigest,
		ParamSnapshotDigest: paramHash,
		RunningReplicas:     runningReplicas,
		RunningSpec:         runningSpec,
		LastExecutionID:     proj.ExecutionRunID,
	}, nil
}
