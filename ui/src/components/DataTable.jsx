// 数据表格组件（DESIGN.md 5.8 & 5.10：表头吸顶、排序、批量操作条、分页贴底、四态完整）。
import React, { useMemo } from "react";
import { Icon, Button } from "./Button";
import { EmptyState, ErrorState, LoadingSkeleton } from "./PageState";
import { commonCopy } from "../i18n/zh-CN";

export function DataTable({
  columns = [],
  rows = [],
  rowKey = "id",
  loading = false,
  refreshing = false,
  error = null,
  onRetry,
  emptyTitle = commonCopy.empty,
  emptyDesc,
  emptyAction,
  selectedKeys,
  onSelectChange,
  batchActions,
  sortKey,
  sortDir,
  onSortChange,
  page = 1,
  pageSize = 20,
  total,
  onPageChange,
  nextCursor,
  hasPrevCursor = false,
  onNextCursor,
  onPrevCursor,
  compact = false,
  inset = false,
  onRowClick,
}) {
  const getKey = (row, idx) => (typeof rowKey === "function" ? rowKey(row, idx) : row?.[rowKey] ?? idx);
  const selectable = Boolean(onSelectChange);
  const selSet = useMemo(() => new Set(selectedKeys || []), [selectedKeys]);

  const allSelected = selectable && rows.length > 0 && rows.every((r, i) => selSet.has(getKey(r, i)));
  const someSelected = selectable && !allSelected && rows.some((r, i) => selSet.has(getKey(r, i)));

  function toggleAll(checked) {
    if (!onSelectChange) return;
    onSelectChange(checked ? rows.map((r, i) => getKey(r, i)) : []);
  }

  function toggleOne(k, checked) {
    if (!onSelectChange) return;
    const next = new Set(selSet);
    if (checked) next.add(k);
    else next.delete(k);
    onSelectChange(Array.from(next));
  }

  const totalCount = total !== undefined ? total : rows.length;
  const totalPages = Math.max(1, Math.ceil(totalCount / Math.max(pageSize, 1)));
  const showFooter = Boolean(onPageChange || onNextCursor || onPrevCursor || total !== undefined);

  if (loading && rows.length === 0) {
    return (
      <div className="table-wrap">
        <LoadingSkeleton rows={6} />
      </div>
    );
  }

  if (error && rows.length === 0) {
    return (
      <div className="table-wrap">
        <ErrorState error={error} onRetry={onRetry} />
      </div>
    );
  }

  return (
    <>
      {refreshing ? <div className="progress-line" role="progressbar" aria-label="正在刷新" /> : null}
      {selectable && selSet.size > 0 ? (
        <div className="batch-bar">
          <span className="num">已选 <strong>{selSet.size}</strong> 项</span>
          <div style={{ display: "flex", gap: 8 }}>{batchActions}</div>
          <Button variant="link" style={{ marginLeft: "auto" }} onClick={() => onSelectChange([])}>取消选择</Button>
        </div>
      ) : null}
      <div className="table-wrap">
        {rows.length === 0 ? (
          <EmptyState title={emptyTitle} desc={emptyDesc} action={emptyAction} />
        ) : (
          <table className={`table ${compact ? "compact" : ""} ${inset ? "inset" : ""}`.trim()}>
            <thead>
              <tr>
                {selectable ? (
                  <th style={{ width: 44 }}>
                    <input
                      type="checkbox"
                      aria-label="全选当前页"
                      checked={allSelected}
                      ref={(el) => { if (el) el.indeterminate = someSelected; }}
                      onChange={(e) => toggleAll(e.target.checked)}
                    />
                  </th>
                ) : null}
                {columns.map((col) => {
                  const sorted = sortKey && col.sortKey === sortKey;
                  return (
                    <th
                      key={col.key || col.title}
                      className={col.align === "right" ? "r" : ""}
                      style={col.width ? { width: col.width } : undefined}
                    >
                      {col.sortKey && onSortChange ? (
                        <button
                          type="button"
                          className="btn link"
                          style={{ color: "inherit", fontWeight: 600 }}
                          onClick={() => onSortChange(col.sortKey, sorted && sortDir === "asc" ? "desc" : "asc")}
                        >
                          {col.title}
                          <span className="hint">{sorted ? (sortDir === "asc" ? "↑" : "↓") : "↕"}</span>
                        </button>
                      ) : col.title}
                    </th>
                  );
                })}
              </tr>
            </thead>
            <tbody>
              {rows.map((row, idx) => {
                const k = getKey(row, idx);
                const selected = selSet.has(k);
                return (
                  <tr
                    key={k}
                    className={selected ? "is-selected" : ""}
                    style={onRowClick ? { cursor: "pointer" } : undefined}
                    onClick={onRowClick ? () => onRowClick(row) : undefined}
                  >
                    {selectable ? (
                      <td onClick={(e) => e.stopPropagation()}>
                        <input
                          type="checkbox"
                          aria-label={`选择第 ${idx + 1} 行`}
                          checked={selected}
                          onChange={(e) => toggleOne(k, e.target.checked)}
                        />
                      </td>
                    ) : null}
                    {columns.map((col) => {
                      const val = col.render ? col.render(row, idx) : row?.[col.key];
                      return (
                        <td
                          key={col.key || col.title}
                          className={[
                            col.align === "right" ? "r" : "",
                            col.mono ? "mono" : "",
                            col.num ? "num" : "",
                            col.nowrap ? "nowrap" : "",
                          ].filter(Boolean).join(" ")}
                        >
                          {val === null || val === undefined || val === "" ? "—" : val}
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
      {showFooter ? (
        <div className="table-foot">
          <span className="hint num">
            {onNextCursor || onPrevCursor
              ? `当前页 ${rows.length} 条`
              : `共 ${totalCount} 条`}
          </span>
          <div className="pager">
            {onNextCursor || onPrevCursor ? (
              <>
                <Button size="sm" disabled={!hasPrevCursor} onClick={onPrevCursor}>上一页</Button>
                <Button size="sm" disabled={!nextCursor} onClick={() => onNextCursor && onNextCursor(nextCursor)}>下一页</Button>
              </>
            ) : onPageChange ? (
              <>
                <button
                  type="button"
                  className="pg"
                  aria-label="上一页"
                  disabled={page <= 1}
                  onClick={() => onPageChange(page - 1)}
                >
                  <Icon name="chev-left" size={14} />
                </button>
                <span className="hint num" style={{ padding: "0 8px" }}>
                  {page} / {totalPages}
                </span>
                <button
                  type="button"
                  className="pg"
                  aria-label="下一页"
                  disabled={page >= totalPages}
                  onClick={() => onPageChange(page + 1)}
                >
                  <Icon name="chev-right" size={14} />
                </button>
              </>
            ) : null}
          </div>
        </div>
      ) : null}
    </>
  );
}
