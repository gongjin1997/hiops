export interface StageProgressInput {
  stageCount?: number;
  scenario?: string;
  status: string;
  currentStep?: string;
}

export interface StageProgress {
  total: number;
  done: number;
  failed: boolean;
  allOk: boolean;
}

/**
 * 依据交付场景阶段数、工程状态与当前步骤计算阶段条进度（与 workflow.EvaluateStepTree 对齐）：
 * - 4 阶段场景（deploy/upgrade/scaleOut/rollback）：scene_confirm(0) -> prepare/子步骤(1) -> execute/deploy_run/verify(2) -> accept(3)
 * - 3 阶段场景（dialingTest）：scene_confirm(0) -> execute/deploy_run/verify(1) -> accept(2)
 * - failed 与 verify_failed 均标失败；stopped、verify_failed、abandoned 保留所处阶段，不退回 0。
 */
export function projectStageProgress(p: StageProgressInput): StageProgress {
  const isThreeStage = p.scenario === "dialingTest" || p.stageCount === 3;
  const total = Math.max(1, p.stageCount || (isThreeStage ? 3 : 4));
  if (p.status === "accepted") return { total, done: total, failed: false, allOk: true };
  const failed = p.status === "failed" || p.status === "verify_failed";
  const execStage = Math.min(total - 1, isThreeStage ? 1 : 2);
  let done: number | undefined;
  switch (p.currentStep) {
    case "scene_confirm":
      done = 0;
      break;
    case "prepare":
    case "version_scripts":
    case "site_plan_params":
    case "precheck":
      done = Math.min(total - 1, 1);
      break;
    case "execute":
    case "deploy_run":
    case "verify":
      done = execStage;
      break;
    case "accept":
      done = Math.max(0, total - 1);
      break;
  }
  if (done === undefined) {
    switch (p.status) {
      case "pending_acceptance":
        done = Math.max(0, total - 1);
        break;
      case "running":
      case "verifying":
      case "stopped":
      case "failed":
      case "verify_failed":
        done = execStage;
        break;
      case "planned":
      case "approved":
        done = Math.min(total - 1, 1);
        break;
      default:
        done = 0;
    }
  }
  return { total, done, failed, allOk: false };
}
