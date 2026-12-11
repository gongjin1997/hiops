// 运行组与编排有向无环图（DAG）可视化组件，附带无障碍列表视图切换（DESIGN.md 5.34 / 21-run-group.png）。
import React, { useState } from "react";
import { Segmented } from "./Toolbar";
import { StatusDot, Tag } from "./Badge";
import { Icon } from "./Button";

export function DagGraph({ columns = [], edges = [], selectedId, onSelect }) {
  const [view, setView] = useState("graph"); // graph | list

  const flatRows = columns.flatMap((col) =>
    (col.nodes || []).map((n) => ({
      ...n,
      member: col.name || col.title || col.id,
      version: col.version || "",
    })),
  );

  return (
    <div className="col fill" style={{ gap: 0 }}>
      <div className="toolbar" style={{ padding: "12px 16px", borderBottom: "1px solid var(--hi-color-border)" }}>
        <Segmented
          value={view}
          onChange={setView}
          options={[
            { value: "graph", label: "编排图" },
            { value: "list", label: "列表视图" },
          ]}
        />
        <span className="hint num" style={{ marginLeft: "auto" }}>
          {columns.length} 列 · {flatRows.length} 个步骤 · {edges.length} 条依赖/同步线
        </span>
      </div>
      {view === "list" ? (
        <div className="table-wrap">
          <table className="table compact inset">
            <thead>
              <tr>
                <th>成员 / 分组</th>
                <th>步骤名称</th>
                <th>类型</th>
                <th>状态</th>
                <th>依赖</th>
              </tr>
            </thead>
            <tbody>
              {flatRows.map((row) => (
                <tr
                  key={row.id || row.key}
                  className={selectedId === (row.id || row.key) ? "is-selected" : ""}
                  style={{ cursor: "pointer" }}
                  onClick={() => onSelect && onSelect(row)}
                >
                  <td>{row.member}{row.version ? <span className="hint mono"> · {row.version}</span> : null}</td>
                  <td className="name">{row.name || row.title || row.key}</td>
                  <td><Tag>{row.kind || row.type || "step"}</Tag></td>
                  <td><StatusDot status={row.status || "pending"} /></td>
                  <td className="mono">{Array.isArray(row.after) && row.after.length ? row.after.join(", ") : "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div
          className="dag-canvas"
          role="img"
          aria-label={`编排图：共 ${columns.length} 列、${flatRows.length} 个步骤`}
        >
          <div className="dag-columns">
            {columns.map((col, cIdx) => (
              <div key={col.id || cIdx} className="dag-col">
                <div className="dag-col-head">
                  <div style={{ fontWeight: 600 }}>{col.name || col.title || `成员 ${cIdx + 1}`}</div>
                  {col.version ? <div className="hint mono">{col.version}</div> : null}
                </div>
                {(col.nodes || []).map((node) => {
                  const id = node.id || node.key;
                  const on = selectedId === id;
                  const st = String(node.status || "").toLowerCase();
                  const stCls = st === "failed" || st === "error" || node.hasError
                    ? "is-error"
                    : st === "succeeded" || st === "done"
                      ? "is-success"
                      : "";
                  return (
                    <button
                      key={id}
                      type="button"
                      className={`dag-node ${on ? "is-on" : ""} ${stCls}`.trim()}
                      title={node.errorMessage || `${node.name || id}（${node.kind || "step"}）`}
                      onClick={() => onSelect && onSelect(node)}
                    >
                      <Icon name="code" size={14} />
                      <span className="truncate" style={{ flex: 1 }}>{node.name || node.title || id}</span>
                      {node.status ? <StatusDot status={node.status} label="" /> : null}
                    </button>
                  );
                })}
              </div>
            ))}
          </div>
          {edges.length > 0 ? (
            <div style={{ marginTop: 16 }}>
              <div className="hint" style={{ marginBottom: 6 }}>依赖与同步关系：</div>
              <div className="chips">
                {edges.map((e, i) => (
                  <Tag key={i} tone={e.error ? "error" : "info"}>
                    {e.from} → {e.to}{e.label ? `（${e.label}）` : ""}
                  </Tag>
                ))}
              </div>
            </div>
          ) : null}
        </div>
      )}
    </div>
  );
}
