// 标签、状态点（含形状区分）、状态标签、环境标签、阶段条与分段进度条（DESIGN.md 5.17 & 5.18）。
import React from "react";
import { resolveStatus } from "../lib/status";
import { envClassLabels } from "../i18n/zh-CN";
import { Icon } from "./Button";

export function Tag({ tone = "neutral", icon, className = "", children }) {
  const toneClass = tone && tone !== "neutral" ? tone : "";
  return (
    <span className={`tag ${toneClass} ${className}`.trim()}>
      {icon ? <Icon name={icon} size={12} strokeWidth={2} /> : null}
      {children}
    </span>
  );
}

export function EnvTag({ envClass = "custom" }) {
  const info = envClassLabels[envClass] || envClassLabels.custom;
  return <Tag tone={info.tone}>{info.label}</Tag>;
}

export function StatusDot({ status, label, tone }) {
  const info = status !== undefined ? resolveStatus(status) : { label: label || "—", tone: tone || "neutral" };
  const resolvedLabel = label || info.label;
  const resolvedTone = tone || info.tone;
  const cls = resolvedTone === "info" ? "processing" : resolvedTone;
  return <span className={`status ${cls}`.trim()}>{resolvedLabel}</span>;
}

export function StatusTag({ status, label, tone }) {
  const info = status !== undefined ? resolveStatus(status) : { label: label || "—", tone: tone || "neutral" };
  const resolvedLabel = label || info.label;
  const resolvedTone = tone || info.tone;
  const tagTone = resolvedTone === "processing" ? "info" : resolvedTone;
  const iconMap = {
    success: "check-circle",
    warning: "warn",
    error: "x-circle",
    info: "clock",
  };
  return <Tag tone={tagTone} icon={iconMap[tagTone]}>{resolvedLabel}</Tag>;
}

export function StageBar({ total = 4, completed = 0, failed = false, currentLabel = "" }) {
  const allDone = !failed && completed >= total;
  const segs = Array.from({ length: total }, (_, idx) => {
    if (allDone) return "all-ok";
    if (failed && idx === completed) return "err";
    if (idx < completed) return "done";
    return "";
  });
  return (
    <span className="stage-bar" aria-label={`第 ${Math.min(completed + 1, total)} 阶段，共 ${total} 阶段：${currentLabel}`}>
      <span className="segs">
        {segs.map((c, i) => <i key={i} className={c} />)}
      </span>
      {currentLabel ? <span className="muted">{currentLabel}</span> : null}
    </span>
  );
}

export function SegmentBar({ ok = 0, run = 0, warn = 0, err = 0, total = 0, showLegend = true }) {
  const sum = Math.max(total, ok + run + warn + err, 1);
  const pct = (v) => `${((v / sum) * 100).toFixed(1)}%`;
  const pending = Math.max(0, sum - ok - run - warn - err);
  return (
    <div>
      <div className="bar" role="img" aria-label={`共 ${sum} 项：成功 ${ok}，进行中 ${run}，警告 ${warn}，失败 ${err}`}>
        {ok > 0 ? <i className="ok" style={{ width: pct(ok) }} /> : null}
        {run > 0 ? <i className="run" style={{ width: pct(run) }} /> : null}
        {warn > 0 ? <i className="warn" style={{ width: pct(warn) }} /> : null}
        {err > 0 ? <i className="err" style={{ width: pct(err) }} /> : null}
      </div>
      {showLegend ? (
        <div className="legend num">
          <StatusDot tone="success" label={`成功 ${ok}`} />
          {run > 0 ? <StatusDot tone="processing" label={`执行中 ${run}`} /> : null}
          {warn > 0 ? <StatusDot tone="warning" label={`待处理 ${warn}`} /> : null}
          {err > 0 ? <StatusDot tone="error" label={`失败 ${err}`} /> : null}
          {pending > 0 ? <StatusDot tone="neutral" label={`等待 ${pending}`} /> : null}
        </div>
      ) : null}
    </div>
  );
}
