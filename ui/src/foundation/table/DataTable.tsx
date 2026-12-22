// 数据表格（DESIGN.md 5.6）：工具栏、表格、表脚（合计与分页）、批量操作和四种状态。业务页面只给列、数据和工具栏。
// 列表页的表格独占一张填满的卡片；表格区在卡片里滚动，表头吸顶，表脚贴着卡片底边。
// 写了 id 的表格在工具栏右侧有“行高”和“列设置”，偏好按 id 存在本机。
import { useContext, useEffect, useMemo, useRef, useState, type Key, type ReactNode } from "react";
import { Button, Flex, Pagination, Select, Table, Typography, type TableProps } from "antd";
import type { ColumnType, SorterResult } from "antd/es/table/interface";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import { useElementSize } from "@/lib/compat/useElementWidth";
import { useFlowLayout, usePhone } from "@/lib/compat/useMedia";
import { isApiError } from "@/lib/request/errors";
import { EmptyState, ErrorState, ForbiddenState, NoMatchState } from "../feedback/States";
import { Panel, PanelHeightContext, type PanelProps } from "../layout/Panel";
import { Toolbar, type BatchAction, type MoreField, type ToolbarBatch, type ToolbarProps } from "../toolbar/Toolbar";
import { columnLabel, isActionColumn, resolveColumns, totalWidth, type Column } from "./columns";
import { PhoneCards } from "./PhoneCards";
import { useTablePrefs, type Density } from "./prefs";
import { ColumnMenu, DensityMenu } from "./TableSettings";
import s from "./dataTable.module.css";

export interface QueryLike {
  isLoading: boolean;
  isFetching: boolean;
  error: unknown;
  refetch: () => unknown;
}

/** 表格数据已经由上层查询读好（详情里的子表）时传这个：不显示加载、刷新和重试。 */
export const LOADED: QueryLike = { isLoading: false, isFetching: false, error: null, refetch: () => undefined };

export type { BatchAction };

export interface DataTableProps<T> {
  /** 表格偏好（显示的列、列顺序、行高）按 id 存在本机，写了 id 才有“行高”和“列设置”。
   *  列表页的主表格、带工具栏的子表都要写；只有几列的小表、选择器里的表格不写 */
  id?: string;
  columns: Column<T>[];
  rowKey: (row: T) => string;
  data: T[] | undefined;
  query: QueryLike;
  /** 工具栏：搜索、筛选、刷新、页面级操作。行高和列设置自动加在刷新右边 */
  toolbar?: ToolbarProps;
  /** 工具栏和表头之间的一条提示（如“刚保存的对象被筛选条件隐藏了”） */
  notice?: ReactNode;
  /**
   * panel：独占一张卡片，卡片填满剩余高度（列表页，默认）；
   * bare：没有卡片外框，填满所在的卡片或分栏（卡片已经有页签、分栏时用）；
   * inset：嵌在表单、抽屉、详情分节里的小表格，1px 外框，按内容高度。
   */
  variant?: "panel" | "bare" | "inset";
  /** panel 变体的卡片头：页签、分区标题、右侧操作、高度 */
  panel?: Pick<PanelProps, "title" | "subtitle" | "extra" | "tabs" | "height" | "aria-label" | "ref" | "tabIndex">;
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
    /** 批量操作：按钮，危险的排在最后 */
    actions: BatchAction[];
    unit?: string;
    disabled?: (row: T) => boolean;
  };
  /** 默认行高；用户在“行高”里选过的优先 */
  density?: Density;
  expandable?: TableProps<T>["expandable"];
  /** 不显示表脚（嵌入的小表格） */
  noFoot?: boolean;
  /** 表脚合计后面的补充（图例、说明） */
  footExtra?: ReactNode;
  rowClassName?: (row: T) => string;
  onRow?: TableProps<T>["onRow"];
  ariaLabel?: string;
}

const SIZE = { compact: "small", default: "middle", loose: "large" } as const;
/** 表头高 40 含底线 */
const HEADER_HEIGHT = 41;

const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ");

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
  const { id, columns, rowKey, data, query, toolbar, notice, variant = "panel", panel, total, page = 1, pageSize = 20, onPageChange, cursor,
    sort, onSortChange, empty, noMatch, selection, density: defaultDensity = "default", expandable, noFoot, footExtra, rowClassName, onRow, ariaLabel } = props;
  const { prefs, update, resetColumns } = useTablePrefs(id);
  const density = prefs.density ?? defaultDensity;
  const resolved = useMemo(() => resolveColumns(columns, prefs), [columns, prefs]);
  const wrapRef = useRef<HTMLDivElement>(null);
  const { height: wrapH } = useElementSize(wrapRef);
  // 手机上一屏只有 360 左右宽：首列和操作列再钉住，中间的列就没地方了。手机上不钉列，整表一起横向滚动（3.6）
  const phone = usePhone();
  const parentHeight = useContext(PanelHeightContext);
  const autoHeight = variant === "panel" ? panel?.height === "auto" : variant === "bare" && parentHeight === "auto";
  const inset = variant === "inset";
  // 卡片按内容高度或内嵌表格时（视口矮、手机、外层/自身 Panel 为 height="auto" 或 variant="inset"），表格区没有固定高度：不按 wrapH 反向撑高空态，避免 ResizeObserver 反馈循环
  const flow = useFlowLayout() || autoHeight || inset;
  const firstLoad = query.isLoading && !data;
  const showSkeleton = useDelayed(firstLoad);
  const rows = data ?? [];
  const selectable = !!selection && !firstLoad;
  const visible = resolved.visible;
  const firstFixed = visible.length > 0 && !isActionColumn(visible[0]);

  // 填满卡片的表格首末列外侧内边距是 24（单元格默认 12，见 overrides.css），这两列的宽度补上多出的 12，内容宽度不变
  const edge = inset ? 0 : 12;
  const antColumns = useMemo(
    () =>
      visible.map((c, i) => {
        const { sortKey, hideable: _h, defaultHidden: _d, label: _l, ...rest } = c;
        const col: ColumnType<T> = { ...rest, key: c.key, title: c.title };
        const outer = (i === 0 && !selectable && !expandable) || i === visible.length - 1;
        if (edge && outer && typeof col.width === "number") col.width += edge;
        // 单行显示，放不下用省略号；操作列不省略
        if (col.ellipsis === undefined && !isActionColumn(c)) col.ellipsis = true;
        // 列多到放不下时整表横向滚动：首列（对象名称）钉在左边，操作列钉在右边
        if (phone) col.fixed = undefined;
        else if (col.fixed === undefined) {
          if (isActionColumn(c)) col.fixed = "right";
          else if (i === 0) col.fixed = "left";
        }
        if (sortKey && onSortChange) {
          col.sorter = true;
          col.sortOrder = toAntSort(sort, sortKey);
          col.sortDirections = ["descend", "ascend"];
          col.showSorterTooltip = false;
        }
        if (showSkeleton && firstLoad) col.render = () => <span className={s.skeleton} style={{ width: `${40 + ((c.key.length * 13) % 45)}%` }} />;
        return col;
      }),
    [visible, sort, onSortChange, showSkeleton, firstLoad, edge, selectable, expandable, phone],
  );
  const scrollX = totalWidth(antColumns, (selectable ? 48 : 0) + (expandable ? 48 : 0));

  // 空、筛选无结果、出错、无权限：表头照常显示，状态在表体中央
  let emptyNode: ReactNode = null;
  if (query.error && !data) {
    emptyNode = isApiError(query.error) && query.error.status === 403
      ? <ForbiddenState description={query.error.message} />
      : <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  } else if (!firstLoad && rows.length === 0) {
    emptyNode = noMatch ? <NoMatchState title={noMatch.title} onClear={noMatch.onClear} /> : <EmptyState {...empty} />;
  }
  const emptyMin = flow ? 160 : Math.max(160, wrapH - HEADER_HEIGHT);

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
      size={SIZE[density]}
      sticky={inset || phone || autoHeight ? undefined : { getContainer: () => wrapRef.current ?? window }}
      tableLayout="fixed"
      scroll={{ x: scrollX }}
      onChange={onChange}
      expandable={expandable && firstFixed && !phone && expandable.fixed === undefined ? { ...expandable, fixed: "left" } : expandable}
      rowClassName={rowClassName}
      onRow={onRow}
      locale={{ emptyText: firstLoad ? (showSkeleton ? null : <div style={{ minHeight: emptyMin }} />) : <div className={s.empty} style={{ minHeight: emptyMin }}>{emptyNode}</div> }}
      rowSelection={
        selectable
          ? {
              selectedRowKeys: selected,
              onChange: (keys) => selection.onChange(keys),
              columnWidth: 48,
              fixed: firstFixed && !phone,
              getCheckboxProps: selection.disabled ? (r) => ({ disabled: selection.disabled?.(r) }) : undefined,
            }
          : undefined
      }
    />
  );

  // 手机上（3.6）：表格换成一列卡片（PhoneCards），行高和列设置用不上；能排序的列改在“筛选”面板里选排序
  const cards = phone ? (
    <PhoneCards<T>
      columns={visible}
      rows={rows}
      rowKey={rowKey}
      loading={firstLoad}
      empty={emptyNode}
      selection={selectable ? selection : undefined}
      expandable={expandable}
      rowClassName={rowClassName}
      onRow={onRow}
      ariaLabel={ariaLabel}
    />
  ) : null;
  const sortable = phone && onSortChange ? columns.filter((c) => c.sortKey) : [];
  const sortField: MoreField | null = sortable.length ? {
    key: "__sort",
    label: msg.common.sortLabel,
    active: false,
    node: (
      <Select
        style={{ width: "100%" }}
        aria-label={msg.common.sortLabel}
        value={sort ?? ""}
        onChange={(v: string) => onSortChange?.(v)}
        options={[
          { value: "", label: msg.common.sortDefault },
          ...sortable.flatMap((c) => [
            { value: `-${c.sortKey}`, label: msg.common.sortOption(columnLabel(c), true) },
            { value: c.sortKey as string, label: msg.common.sortOption(columnLabel(c), false) },
          ]),
        ]}
      />
    ),
  } : null;

  const settings = id && !phone ? (
    <>
      <DensityMenu value={density} onChange={(d) => update({ density: d })} />
      <ColumnMenu
        resolved={resolved}
        onToggle={(key, shown) => update({ columns: { ...prefs.columns, [key]: shown } })}
        onMove={(order) => update({ order })}
        onReset={resetColumns}
      />
    </>
  ) : null;

  // 勾选了行时，工具栏左边的搜索和筛选换成批量操作，右边的刷新和表格设置保留：这一行高度不变，表格不跳动
  const batch: ToolbarBatch | undefined = selection && selected.length > 0
    ? {
        count: selected.length,
        unit: selection.unit,
        actions: selection.actions,
        onClear: () => {
          // 按钮随批量操作一起消失：先把焦点交给表头的全选框，再清空，焦点不会落到页面上
          wrapRef.current?.querySelector<HTMLInputElement>('thead input[type="checkbox"]')?.focus();
          selection.onChange([]);
        },
      }
    : undefined;
  // 只有标题、没有工具栏的卡片表格：行高和列设置放进卡片头右侧，不为两个图标单独占一行
  const settingsInHead = variant === "panel" && !!panel?.title && !toolbar && !batch && !sortField && !!settings;
  const head: ReactNode = !settingsInHead && (toolbar || settings || batch || sortField) ? (
    <Toolbar
      {...toolbar}
      moreFields={sortField ? [...(toolbar?.moreFields ?? []), sortField] : toolbar?.moreFields}
      inset={inset}
      batch={batch}
      tools={(toolbar?.tools || settings) && (
        <>
          {toolbar?.tools}
          {settings}
        </>
      )}
    />
  ) : null;

  const pageCount = total ? Math.ceil(total / pageSize) : 0;
  const foot = noFoot ? null : (
    <Flex align="center" gap={16} className={s.foot}>
      {cursor ? (
        <>
          <Typography.Text type="secondary" className="hi-num">{msg.common.pageRows(formatNumber(rows.length))}</Typography.Text>
          {/* 只有一页时不摆两个点不了的按钮 */}
          {(cursor.hasPrev || cursor.hasNext) && <Flex gap={8} className={s.pager}>
          <Button icon={<ChevronLeft size={16} aria-hidden />} disabled={!cursor.hasPrev} onClick={cursor.onPrev}>{msg.common.prevPage}</Button>
          <Button icon={<ChevronRight size={16} aria-hidden />} iconPlacement="end" disabled={!cursor.hasNext} onClick={cursor.onNext}>{msg.common.nextPage}</Button>
          </Flex>}
        </>
      ) : (
        <>
          <Typography.Text type="secondary" className="hi-num">{msg.common.total(formatNumber(total ?? rows.length))}</Typography.Text>
          {footExtra}
          {onPageChange && (
            <Pagination
              className={s.pager}
              current={page}
              pageSize={pageSize}
              total={total ?? rows.length}
              showSizeChanger={!phone}
              pageSizeOptions={[10, 20, 50, 100]}
              showQuickJumper={!phone && pageCount > 20}
              simple={phone}
              onChange={(p, ps) => {
                onPageChange(ps !== pageSize ? 1 : p, ps);
                wrapRef.current?.scrollTo({ top: 0 });
              }}
            />
          )}
        </>
      )}
    </Flex>
  );

  const frame = (
    <div className={cx(s.frame, inset ? s.inset : !autoHeight && s.fill)}>
      {head}
      {notice && <div className={s.notice}>{notice}</div>}
      <div ref={wrapRef} className={cx(s.wrap, inset ? "hi-table-inset" : "hi-table-card")}>
        {cards ?? tableNode}
      </div>
      {foot}
    </div>
  );
  if (variant !== "panel") return frame;
  return (
    <Panel {...panel} extra={settingsInHead ? <>{panel?.extra}{settings}</> : panel?.extra} padding="none">
      {frame}
    </Panel>
  );
}
