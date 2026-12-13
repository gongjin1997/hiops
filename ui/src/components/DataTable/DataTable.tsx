// 数据表格（DESIGN.md 5.8、5.10、5.27）：表格、分页、批量操作条、四种状态。业务页面只给列和数据。
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type Key, type ReactNode } from "react";
import { Link } from "react-router";
import { Button, Dropdown, Pagination, Table, type MenuProps, type TableProps } from "antd";
import type { ColumnType, SorterResult } from "antd/es/table/interface";
import { ChevronDown, ChevronLeft, ChevronRight, X } from "lucide-react";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import { EmptyState, ErrorState, ForbiddenState, NoMatchState } from "@/components/States/States";
import { RowAction } from "@/components/IconButton/IconButton";
import { isApiError } from "@/lib/request/errors";
import { ACTION_KEYS, fitColumns } from "./fitColumns";
import s from "./dataTable.module.css";

export interface Column<T> extends Omit<ColumnType<T>, "sorter" | "sortOrder" | "key" | "title"> {
  key: string;
  title: ReactNode;
  /** 服务端支持排序的字段名；不写则不能排序 */
  sortKey?: string;
  /** 表格设置里能否隐藏（名称列和操作列不能） */
  hideable?: boolean;
  /** 卡片放不下时的去留：1 始终显示；3 最先收起；不写是 2（从右往左收起）。名称列、操作列始终显示 */
  priority?: 1 | 2 | 3;
  /** 放不下时不压缩这一列，宁可收起别的列。时间列用，配 TIME_WIDTH，免得时间被截成“…” */
  keepWidth?: boolean;
}

/** 时间列宽：放得下完整的 YYYY-MM-DD HH:mm:ss（14px 等宽数字约 157）加两侧内边距 24。 */
export const TIME_WIDTH = 188;

export interface QueryLike {
  isLoading: boolean;
  isFetching: boolean;
  error: unknown;
  refetch: () => unknown;
}

/** 表格数据已经由上层查询读好（详情里的子表）时传这个：不显示加载、刷新和重试。 */
export const LOADED: QueryLike = { isLoading: false, isFetching: false, error: null, refetch: () => undefined };

export interface DataTableProps<T> {
  columns: Column<T>[];
  rowKey: (row: T) => string;
  data: T[] | undefined;
  query: QueryLike;
  total?: number;
  page?: number;
  pageSize?: number;
  onPageChange?: (page: number, pageSize: number) => void;
  /** 游标翻页（审计、执行记录、调用记录）：上一页、下一页，不显示总页数 */
  cursor?: { hasPrev: boolean; hasNext: boolean; onPrev: () => void; onNext: () => void };
  sort?: string;
  onSortChange?: (sort: string) => void;
  empty: { title: ReactNode; description?: ReactNode; action?: ReactNode };
  noMatch?: { title: ReactNode; onClear: () => void } | false;
  selection?: {
    selected: Key[];
    onChange: (keys: Key[]) => void;
    /** 批量操作：文字按钮，危险的在最后 */
    actions: { key: string; label: ReactNode; onClick: () => void; danger?: boolean; disabled?: boolean }[];
    unit?: string;
    disabled?: (row: T) => boolean;
  };
  density?: "standard" | "compact";
  expandable?: TableProps<T>["expandable"];
  /** 嵌在表单或面板里的表格：1px 外框、圆角 8，首末列内边距 16 */
  inset?: boolean;
  /** 不渲染卡片脚（嵌入式小表格） */
  noFoot?: boolean;
  footExtra?: ReactNode;
  rowClassName?: (row: T) => string;
  onRow?: TableProps<T>["onRow"];
  ariaLabel?: string;
}

function useDelayed(flag: boolean, ms = 300) {
  const [v, setV] = useState(false);
  useEffect(() => {
    if (!flag) {
      setV(false);
      return;
    }
    const t = window.setTimeout(() => setV(true), ms);
    return () => window.clearTimeout(t);
  }, [flag, ms]);
  return v;
}

function toAntSort(sort: string | undefined, key: string | undefined): "ascend" | "descend" | null {
  if (!sort || !key) return null;
  if (sort === key) return "ascend";
  if (sort === `-${key}`) return "descend";
  return null;
}

export function DataTable<T extends object>(props: DataTableProps<T>) {
  const { columns, rowKey, data, query, total, page = 1, pageSize = 20, onPageChange, cursor, sort, onSortChange, empty, noMatch, selection,
    density = "standard", expandable, inset, noFoot, footExtra, rowClassName, onRow, ariaLabel } = props;
  const wrapRef = useRef<HTMLDivElement>(null);
  const [wrapH, setWrapH] = useState(0);
  const [wrapW, setWrapW] = useState(0);
  useLayoutEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const measure = () => {
      setWrapH(el.clientHeight);
      setWrapW(el.clientWidth);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const firstLoad = query.isLoading && !data;
  const showSkeleton = useDelayed(firstLoad);
  const refreshing = query.isFetching && !firstLoad;
  const rows = data ?? [];

  // 16:9 屏幕上不出现横向滚动条：按卡片宽度压缩列宽、收起次要列（fitColumns）
  const extraWidth = (selection && !firstLoad ? 48 : 0) + (expandable ? 48 : 0);
  const fit = useMemo(
    () => fitColumns(columns.map((c) => ({ key: c.key, width: c.width as number | string | undefined, priority: c.priority, keepWidth: c.keepWidth })), wrapW, extraWidth),
    [columns, wrapW, extraWidth],
  );

  const antColumns = useMemo(
    () =>
      columns.filter((c) => fit.visible.includes(c.key)).map((c) => {
        const { sortKey, hideable: _h, priority: _p, keepWidth: _k, ...rest } = c;
        const col: ColumnType<T> = { ...rest, key: c.key, title: c.title };
        if (fit.widths[c.key] !== undefined) col.width = fit.widths[c.key];
        // 单行显示，放不下用省略号；操作列不省略
        if (col.ellipsis === undefined && !ACTION_KEYS.has(c.key)) col.ellipsis = true;
        if (sortKey && onSortChange) {
          col.sorter = true;
          col.sortOrder = toAntSort(sort, sortKey);
          col.sortDirections = ["descend", "ascend"];
          col.showSorterTooltip = false;
        }
        if (showSkeleton && firstLoad) col.render = () => <span className={s.skeleton} style={{ width: `${40 + ((c.key.length * 13) % 45)}%` }} />;
        return col;
      }),
    [columns, fit, sort, onSortChange, showSkeleton, firstLoad],
  );

  // 空、筛选无结果、出错、无权限：表头照常显示，状态在表体中央（5.8、5.27）
  let emptyNode: ReactNode = null;
  if (query.error && !data) {
    emptyNode = isApiError(query.error) && query.error.status === 403
      ? <ForbiddenState description={query.error.message} />
      : <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  } else if (!firstLoad && rows.length === 0) {
    emptyNode = noMatch ? <NoMatchState title={noMatch.title} onClear={noMatch.onClear} /> : <EmptyState {...empty} />;
  }
  const emptyMin = Math.max(160, wrapH - 42);

  const onChange: TableProps<T>["onChange"] = (_p, _f, sorter) => {
    if (!onSortChange) return;
    const one = (Array.isArray(sorter) ? sorter[0] : sorter) as SorterResult<T> | undefined;
    const col = columns.find((c) => c.key === one?.columnKey);
    if (!one?.order || !col?.sortKey) onSortChange("");
    else onSortChange(one.order === "descend" ? `-${col.sortKey}` : col.sortKey);
  };

  const selected = selection?.selected ?? [];
  const tableNode = (
    <Table<T>
      aria-label={ariaLabel}
      columns={antColumns}
      dataSource={firstLoad ? (showSkeleton ? (Array.from({ length: 5 }, (_, i) => ({ __sk: i }) as unknown as T)) : []) : rows}
      rowKey={(r) => (firstLoad ? String((r as unknown as { __sk: number }).__sk) : rowKey(r))}
      pagination={false}
      size={density === "compact" ? "small" : undefined}
      sticky={inset ? undefined : { getContainer: () => wrapRef.current ?? window }}
      tableLayout="fixed"
      scroll={fit.scrollX ? { x: fit.scrollX } : undefined}
      onChange={onChange}
      expandable={expandable}
      rowClassName={rowClassName}
      onRow={onRow}
      locale={{ emptyText: firstLoad ? (showSkeleton ? null : <div style={{ minHeight: emptyMin }} />) : <div className={s.empty} style={{ minHeight: emptyMin }}>{emptyNode}</div> }}
      rowSelection={
        selection && !firstLoad
          ? {
              selectedRowKeys: selected,
              onChange: (keys) => selection.onChange(keys),
              columnWidth: 48,
              getCheckboxProps: selection.disabled ? (r) => ({ disabled: selection.disabled?.(r) }) : undefined,
            }
          : undefined
      }
    />
  );

  const pageCount = total ? Math.ceil(total / pageSize) : 0;
  const foot = noFoot ? null : (
    <div className={s.foot}>
      {cursor ? (
        <div className={s.pager}>
          <Button icon={<ChevronLeft size={16} aria-hidden />} disabled={!cursor.hasPrev} onClick={cursor.onPrev}>{msg.common.prevPage}</Button>
          <Button disabled={!cursor.hasNext} onClick={cursor.onNext}>
            {msg.common.nextPage}
            <ChevronRight size={16} aria-hidden />
          </Button>
        </div>
      ) : (
        <>
          <span className={s.total}>{msg.common.total(formatNumber(total ?? rows.length))}</span>
          {footExtra}
          {onPageChange && (
            <div className={s.pager}>
              <Pagination
                current={page}
                pageSize={pageSize}
                total={total ?? rows.length}
                showSizeChanger
                pageSizeOptions={[10, 20, 50, 100]}
                showQuickJumper={pageCount > 20}
                onChange={(p, ps) => {
                  onPageChange(ps !== pageSize ? 1 : p, ps);
                  wrapRef.current?.scrollTo({ top: 0 });
                }}
              />
            </div>
          )}
        </>
      )}
    </div>
  );

  return (
    <>
      {refreshing && <div className={s.progress} role="progressbar" aria-label={msg.common.loading} />}
      <div ref={wrapRef} className={[inset ? s.inset : s.wrap, selected.length ? s.wrapBatch : "", inset ? "hi-table-inset" : "hi-table-card"].join(" ")}>
        {tableNode}
      </div>
      {foot}
      {selection && selected.length > 0 && (
        <BatchBar count={selected.length} unit={selection.unit} actions={selection.actions} onClear={() => selection.onChange([])} />
      )}
    </>
  );
}

function BatchBar({ count, unit, actions, onClear }: { count: number; unit?: string; actions: NonNullable<DataTableProps<object>["selection"]>["actions"]; onClear: () => void }) {
  const ordered = [...actions.filter((a) => !a.danger), ...actions.filter((a) => a.danger)];
  return (
    <div className={s.batch} role="region" aria-live="polite" aria-label={msg.common.selectedAnnounce(formatNumber(count), unit)}>
      <span className={s.batchCount}>
        {msg.common.selectedPrefix} <b>{formatNumber(count)}</b> {unit ?? msg.common.defaultUnit}
      </span>
      <span className={s.batchSep} aria-hidden />
      {ordered.map((a) => (
        <button key={a.key} type="button" className={[s.batchBtn, a.danger ? s.batchDanger : ""].join(" ")} onClick={a.onClick} disabled={a.disabled}>
          {a.label}
        </button>
      ))}
      <button type="button" className={[s.batchBtn, s.batchClose].join(" ")} aria-label={msg.common.clearSelection} title={msg.common.clearSelection} onClick={onClear}>
        <X size={16} aria-hidden />
      </button>
    </div>
  );
}

/** 名称列：进入详情的链接（整行不可点，避免误触）。 */
export function NameLink({ to, children }: { to: string; children: ReactNode }) {
  return <Link to={to} className={s.name}>{children}</Link>;
}

/** 行内操作。禁用时必须写原因（disabledReason）：可见的按钮悬停显示，“更多”菜单里直接写在名称下面。 */
export type RowActionDef = {
  key: string;
  label: ReactNode;
  onClick: () => void;
  danger?: boolean;
} & ({ disabled?: false; disabledReason?: undefined } | { disabled: boolean; disabledReason: string });

/** 把操作转成下拉菜单项（行内“更多”、侧栏列表项的“更多”共用）：危险操作前加分割线；禁用项在名称下面写原因。 */
export function actionMenuItems(actions: (RowActionDef | false | null | undefined)[]): NonNullable<MenuProps["items"]> {
  const list = actions.filter(Boolean) as RowActionDef[];
  return list.flatMap((a, i) => {
    const label = a.disabled ? (
      <span className={s.moreItem}>
        <span>{a.label}</span>
        <span className={s.moreReason}>{a.disabledReason}</span>
      </span>
    ) : a.label;
    const item = { key: a.key, label, danger: a.danger, disabled: a.disabled, onClick: a.onClick };
    return a.danger && i > 0 && !list[i - 1]?.danger ? [{ type: "divider" as const, key: `d-${a.key}` }, item] : [item];
  });
}

/** 行内操作：最常用的在前，最多 3 个可见，其余收进“更多 ▾”；危险操作在“更多”里的最后。 */
export function RowActions({ actions, max = 3 }: { actions: (RowActionDef | false | null | undefined)[]; max?: number }) {
  const list = actions.filter(Boolean) as RowActionDef[];
  const safe = list.filter((a) => !a.danger);
  const danger = list.filter((a) => a.danger);
  const overflow = safe.length + danger.length > max;
  const visible = overflow ? safe.slice(0, max - 1) : safe;
  const hidden = overflow ? [...safe.slice(max - 1), ...danger] : danger;
  return (
    <span className={s.actions}>
      {visible.map((a) => (
        <RowAction key={a.key} onClick={a.onClick} disabled={a.disabled} disabledReason={a.disabledReason}>{a.label}</RowAction>
      ))}
      {hidden.length > 0 && (
        <Dropdown
          trigger={["click"]}
          menu={{ items: actionMenuItems(hidden) }}
        >
          <RowAction className={s.moreBtn}>
            {msg.common.more}
            <ChevronDown size={14} aria-hidden />
          </RowAction>
        </Dropdown>
      )}
    </span>
  );
}
