// 三级步骤树组件（DESIGN.md 5.13：结构、状态与门控完全由后端返回 JSON 驱动，页面不定义流程）。
import React from "react";

function mapStepClass(status, active) {
  if (active) return "on";
  const s = String(status || "").toLowerCase();
  if (["done", "succeeded", "success", "passed", "accepted", "approved", "verified"].includes(s)) return "done";
  if (["running", "preparing", "in_progress", "processing"].includes(s)) return "run";
  if (["failed", "fail", "error", "rejected", "blocked"].includes(s)) return "fail";
  return "todo";
}

function flattenNodes(nodes = [], level = 1, acc = []) {
  for (const node of nodes) {
    acc.push({ ...node, level });
    if (Array.isArray(node.children) && node.children.length > 0) {
      flattenNodes(node.children, Math.min(level + 1, 3), acc);
    }
  }
  return acc;
}

export function StepTree({ nodes = [], activeKey, onSelect }) {
  const flat = flattenNodes(nodes);
  return (
    <div className="scroll fill" style={{ padding: "8px 0" }} role="navigation" aria-label="流程步骤">
      {flat.map((node) => {
        const key = node.key || node.id || node.stepKey;
        const active = key === activeKey;
        const stCls = mapStepClass(node.status, active);
        const lvCls = node.level === 1 ? "l1" : node.level === 2 ? "l2" : "l3";
        return (
          <button
            key={key}
            type="button"
            className={`tl-row ${lvCls} ${stCls}`}
            aria-current={active ? "step" : undefined}
            title={node.gateReason || node.description || node.label || node.title || node.name}
            onClick={() => onSelect && onSelect(node)}
          >
            <span className="node" aria-hidden="true" />
            <span className="truncate">{node.label || node.title || node.name || key}</span>
            {node.meta ? <span className="meta num">{node.meta}</span> : null}
          </button>
        );
      })}
    </div>
  );
}
