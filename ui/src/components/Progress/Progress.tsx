// 阶段条与分段进度条（DESIGN.md 5.18）。长时间的任务显示阶段、已用时和“更新于”，不编造百分比。
import { msg } from "@/i18n";
import { StatusDot } from "@/components/Status/Status";
import type { Tone } from "@/lib/status";
import s from "./progress.module.css";

/**
 * 阶段条：段数等于场景的一级阶段数。已完成的段墨色，失败的段错误色，全部完成且成功时全部成功色，未到的段浅底。
 * done：已完成的阶段数；failed：停在第 done 段失败；allOk：全部完成且成功。
 */
export function StageBar({ total, done, failed, allOk, label }: { total: number; done: number; failed?: boolean; allOk?: boolean; label: string }) {
  const segs = Array.from({ length: Math.max(1, total) }, (_, i) => {
    if (allOk) return s.ok;
    if (i < done) return s.done;
    if (i === done && failed) return s.fail;
    return "";
  });
  const current = Math.min(total, failed ? done + 1 : Math.max(1, done + (allOk ? 0 : 1)));
  return (
    <span className={s.stage} role="img" aria-label={msg.common.stageOf(current, total, label)}>
      <span className={s.bars} aria-hidden>{segs.map((c, i) => <i key={i} className={c} />)}</span>
      <span>{label}</span>
    </span>
  );
}

export interface SegmentPart {
  tone: Extract<Tone, "success" | "processing" | "warning" | "error" | "neutral">;
  label: string;
  count: number;
}

/** 分段进度条：一批服务或主机的执行情况；成功、进行中、失败三段，等待的留底槽色；下方是图例。 */
export function SegmentBar({ parts, total, legend = true }: { parts: SegmentPart[]; total?: number; legend?: boolean }) {
  const sum = total ?? parts.reduce((a, p) => a + p.count, 0);
  const cls: Record<SegmentPart["tone"], string> = { success: s.segOk, processing: s.segRun, warning: s.segWarn, error: s.segErr, neutral: "" };
  const summary = parts.map((p) => `${p.label} ${p.count}`).join(msg.common.listSep);
  return (
    <div className={s.segWrap}>
      <div className={s.seg} role="img" aria-label={summary}>
        {parts.filter((p) => p.tone !== "neutral" && p.count > 0).map((p) => (
          <i key={p.label} className={cls[p.tone]} style={{ width: `${sum ? (p.count / sum) * 100 : 0}%` }} />
        ))}
      </div>
      {legend && (
        <div className={s.legend}>
          {parts.map((p) => (
            <StatusDot key={p.label} tone={p.tone} small>
              {p.label}
              <b>{p.count}</b>
            </StatusDot>
          ))}
        </div>
      )}
    </div>
  );
}
