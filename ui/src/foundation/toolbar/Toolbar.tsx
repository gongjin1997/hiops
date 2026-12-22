// 工具栏与筛选（DESIGN.md 5.7）：左边搜索框、下拉筛选、更多筛选、重置；右边更新时间、刷新、表格设置 | 页面级操作。
// 表格勾选了行时，左边换成批量操作（DESIGN.md 5.6），这一行的高度和位置不变。
// 没有“查询”按钮：筛选即时生效，全部写进查询串（useListState）。工具栏始终一行：放不下的筛选自动收进“更多筛选”。
import { Children, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { Badge, Button, Divider, Drawer, Dropdown, Flex, Input, Popover, Select, Typography, type MenuProps } from "antd";
import { ChevronDown, ListFilter, RefreshCw, Search } from "lucide-react";
import { formatNumber, formatTime, timeHint } from "@/lib/format";
import { useDisplayTimezone } from "@/lib/format/site";
import { useElementWidth } from "@/lib/compat/useElementWidth";
import { usePhone } from "@/lib/compat/useMedia";
import { msg } from "@/i18n";
import { IconButton } from "../display/IconButton";
import { useBottomBar } from "./bottomBar";
import s from "./toolbar.module.css";

export interface FilterDef {
  key: string;
  /** 字段名：未选时是占位，选中后显示“字段：值” */
  label: string;
  options: { value: string; label: ReactNode; disabled?: boolean }[];
  value?: string;
  onChange: (v: string | undefined) => void;
  width?: number;
  loading?: boolean;
  showSearch?: boolean;
  /** 必选的范围（产品版本这类决定整页数据的对象）：没有清除按钮，排在筛选最前 */
  required?: boolean;
}

/** 收在“更多筛选”气泡里的自定义条件（文字条件、时间范围等）：页面只给标签、控件和是否生效，位置由工具栏决定 */
export interface MoreField {
  key: string;
  label: string;
  /** 条件是否生效：计入“更多筛选”按钮上的数量 */
  active: boolean;
  node: ReactNode;
}

/** 批量操作的一个按钮。 */
export interface BatchAction {
  key: string;
  label: ReactNode;
  onClick: () => void;
  danger?: boolean;
  disabled?: boolean;
}

/** 勾选了行时工具栏左边显示的内容：数量、取消选择、批量操作。 */
export interface ToolbarBatch {
  count: number;
  unit?: string;
  actions: BatchAction[];
  onClear: () => void;
}

export interface ToolbarProps {
  search?: { value: string; onChange: (v: string) => void; placeholder: string; width?: number };
  /** 下拉筛选：按顺序排，放不下的收进“更多筛选” */
  filters?: FilterDef[];
  /** 自定义的更多筛选（气泡卡片或抽屉由调用方提供） */
  moreFilters?: ReactNode;
  /** 总是收在“更多筛选”里的自定义条件，和放不下的下拉筛选共用一个气泡；工具栏因此始终一行 */
  moreFields?: MoreField[];
  filtered?: boolean;
  onReset?: () => void;
  /** 数据最后更新时间（毫秒） */
  updatedAt?: number;
  onRefresh?: () => void;
  refreshing?: boolean;
  /** 刷新右边的工具：视图切换等；表格的行高和列设置由数据表格自动加上 */
  tools?: ReactNode;
  /** 页面级操作：默认按钮不超过 2 个，主按钮在最右 */
  actions?: ReactNode;
  /** 筛选后面的其他控件（时间范围等） */
  children?: ReactNode;
  /** 勾选了行时的批量操作（DataTable 传入）：顶替左边的搜索和筛选，隐藏页面级操作；更新时间、刷新、行高和列设置保留 */
  batch?: ToolbarBatch;
  /** 在 inset 表格里（DataTable 传入）：左右内边距 12，和表格首列、表脚对齐 */
  inset?: boolean;
}

const SEARCH_WIDTH = 280;
const FILTER_WIDTH = 148;
const CHILD_WIDTH = 156;
const MORE_WIDTH = 132;
const GAP = 8;

/** 搜索框：回车或停止输入 300ms 后生效；输入法组合输入期间不触发。 */
export function SearchInput({ value, onChange, placeholder, width = SEARCH_WIDTH }: { value: string; onChange: (v: string) => void; placeholder: string; width?: number | "100%" }) {
  const [text, setText] = useState(value);
  const composing = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => setText(value), [value]);
  const commit = (v: string) => {
    window.clearTimeout(timer.current);
    if (v.trim() !== value) onChange(v);
  };
  return (
    <Input
      style={{ width }}
      prefix={<Search size={16} aria-hidden />}
      allowClear
      value={text}
      placeholder={placeholder}
      aria-label={placeholder}
      onChange={(e) => {
        const v = e.target.value;
        setText(v);
        if (composing.current) return;
        window.clearTimeout(timer.current);
        timer.current = window.setTimeout(() => commit(v), 300);
        if (!v) commit("");
      }}
      onCompositionStart={() => { composing.current = true; }}
      onCompositionEnd={(e) => {
        composing.current = false;
        const v = (e.target as HTMLInputElement).value;
        window.clearTimeout(timer.current);
        timer.current = window.setTimeout(() => commit(v), 300);
      }}
      onPressEnter={(e) => { if (!composing.current) commit((e.target as HTMLInputElement).value); }}
    />
  );
}

/** 下拉筛选：占位就是字段名，选中后显示“状态：进行中”，选中即生效。 */
export function FilterSelect({ label, options, value, onChange, width = FILTER_WIDTH, loading, showSearch, required, block }: Omit<FilterDef, "key"> & { block?: boolean }) {
  return (
    <Select
      style={{ width: block ? "100%" : width }}
      placeholder={label}
      aria-label={label}
      allowClear={!required}
      value={value || undefined}
      options={options}
      loading={loading}
      showSearch={showSearch ?? options.length > 8}
      optionFilterProp="label"
      labelRender={(item) => msg.common.filterValue(label, item.label)}
      onChange={(v) => onChange(v ?? undefined)}
      popupMatchSelectWidth={false}
    />
  );
}

/** “更多筛选”：工具栏放不下的筛选收在这里；按钮上的数字是其中已选的个数。 */
function MoreFilters({ filters, fields = [] }: { filters: FilterDef[]; fields?: MoreField[] }) {
  const active = filters.filter((f) => f.value).length + fields.filter((f) => f.active).length;
  const content = (
    <Flex vertical gap={12} className={s.more}>
      {filters.map(({ key, ...f }) => (
        <Flex key={key} vertical gap={4}>
          <Typography.Text type="secondary" className={s.moreLabel}>{f.label}</Typography.Text>
          <FilterSelect {...f} block />
        </Flex>
      ))}
      {fields.map((f) => (
        <Flex key={f.key} vertical gap={4}>
          <Typography.Text type="secondary" className={s.moreLabel}>{f.label}</Typography.Text>
          {f.node}
        </Flex>
      ))}
    </Flex>
  );
  return (
    <Popover trigger="click" placement="bottomLeft" content={content} arrow={false}>
      <Button icon={<ListFilter size={16} aria-hidden />}>
        {msg.common.moreFilters}
        {active > 0 && <Badge count={active} size="small" color="var(--hi-color-primary)" />}
      </Button>
    </Popover>
  );
}

/** “更新于 14:32:08”。 */
export function UpdatedAt({ at }: { at?: number }) {
  const zone = useDisplayTimezone();
  if (!at) return null;
  return (
    <Typography.Text type="secondary" className={s.updated} title={timeHint(at, zone)}>
      {msg.common.updatedAt(formatTime(at, zone).slice(-8))}
    </Typography.Text>
  );
}

export function RefreshButton({ onRefresh, refreshing, disabled }: { onRefresh: () => void; refreshing?: boolean; disabled?: boolean }) {
  return (
    <IconButton
      label={msg.common.refresh}
      icon={<RefreshCw size={16} aria-hidden className={refreshing ? "hi-spin" : undefined} />}
      onClick={onRefresh}
      disabled={disabled}
    />
  );
}

/** 一行放得下几个下拉筛选：按工具栏的实际宽度算，量不到（测试环境）时全部显示。 */
// moreShown：“更多筛选”按钮反正要出现（有 moreFields），它的宽度已经算在 fixed 里，折叠时不再重复预留
function useInlineFilters(width: number, rightWidth: number, filters: FilterDef[], fixed: number, moreShown: boolean): number {
  return useMemo(() => {
    if (!width || filters.length === 0) return filters.length;
    const available = width - rightWidth - fixed;
    const widths = filters.map((f) => (f.width ?? FILTER_WIDTH) + GAP);
    if (widths.reduce((a, b) => a + b, 0) <= available) return filters.length;
    let used = moreShown ? 0 : MORE_WIDTH + GAP;
    let n = 0;
    while (n < widths.length && used + widths[n] <= available) used += widths[n++];
    return n;
  }, [width, rightWidth, filters, fixed, moreShown]);
}

/** “已选 N 条”“取消选择”和竖线大约占的宽度；按钮按每字 14 估宽，量不到（测试环境）时全部显示 */
const BATCH_FIXED = 176;
const MORE_ACTIONS = 104;
const actionWidth = (a: BatchAction) => 32 + (typeof a.label === "string" ? a.label.length : 6) * 14 + GAP;

/** 批量操作：工具栏仍是一行。放不下的按钮收进“更多”；一个都放不下时全部收进“批量操作”。危险的排在最后。 */
function BatchGroup({ count, unit, actions, onClear, available }: ToolbarBatch & { available: number }) {
  const ordered = [...actions.filter((a) => !a.danger), ...actions.filter((a) => a.danger)];
  let inline = ordered.length;
  if (available > 0) {
    const room = available - BATCH_FIXED;
    const widths = ordered.map(actionWidth);
    if (widths.reduce((x, y) => x + y, 0) > room) {
      let used = MORE_ACTIONS;
      inline = 0;
      while (inline < widths.length && used + widths[inline] <= room) used += widths[inline++];
    }
  }
  const shown = ordered.slice(0, inline);
  const folded = ordered.slice(inline);
  const safe = folded.filter((a) => !a.danger);
  const danger = folded.filter((a) => a.danger);
  const item = (a: BatchAction) => ({ key: a.key, label: a.label, danger: a.danger, disabled: a.disabled, onClick: a.onClick });
  const items: MenuProps["items"] = [...safe.map(item), ...(safe.length && danger.length ? [{ type: "divider" as const }] : []), ...danger.map(item)];
  return (
    <Flex align="center" gap={GAP} role="region" aria-live="polite" aria-label={msg.common.selectedAnnounce(formatNumber(count), unit)}>
      <Typography.Text className={s.nowrap}>
        {msg.common.selectedPrefix} <Typography.Text strong className="hi-num">{formatNumber(count)}</Typography.Text> {unit ?? msg.common.defaultUnit}
      </Typography.Text>
      <Button type="link" size="small" onClick={onClear}>{msg.common.clearSelection}</Button>
      {ordered.length > 0 && <Divider orientation="vertical" className={s.divider} />}
      {shown.map((a) => (
        <Button key={a.key} danger={a.danger} disabled={a.disabled} onClick={a.onClick}>
          {a.label}
        </Button>
      ))}
      {folded.length > 0 && (
        <Dropdown trigger={["click"]} menu={{ items }}>
          <Button icon={<ChevronDown size={16} aria-hidden />} iconPlacement="end">
            {shown.length ? msg.common.more : msg.common.batchActions}
          </Button>
        </Dropdown>
      )}
    </Flex>
  );
}

/** 手机上的工具栏（DESIGN.md 5.7）：一行搜索框和“筛选”按钮；下拉筛选、更多筛选里的条件和时间范围这类控件全部放进从底部升起的“筛选”面板，
 *  选了几项就在按钮上标几；刷新和视图切换这类工具留在这一行；页面级操作放到屏幕底部一条操作栏里，拇指够得着。 */
function PhoneToolbar({ search, filters = [], moreFilters, moreFields = [], filtered, onReset, onRefresh, refreshing, tools, actions, children, inset }: ToolbarProps) {
  const [open, setOpen] = useState(false);
  const bottom = useBottomBar(!!actions && !inset);
  const hasPanel = filters.length > 0 || moreFields.length > 0 || Children.count(children) > 0;
  const active = filters.filter((f) => f.value).length + moreFields.filter((f) => f.active).length;
  const label = (text: string) => <Typography.Text type="secondary" className={s.moreLabel}>{text}</Typography.Text>;
  const cls = [s.bar, s.phoneBar, inset && s.inset].filter(Boolean).join(" ");
  return (
    <div className={cls} role="toolbar">
      {search && <div className={s.phoneSearch}><SearchInput {...search} width="100%" /></div>}
      {hasPanel && (
        <Button icon={<ListFilter size={16} aria-hidden />} onClick={() => setOpen(true)} aria-haspopup="dialog" className={s.phoneFilter}>
          {msg.common.filter}
          {active > 0 && <Badge count={active} size="small" color="var(--hi-color-primary)" />}
        </Button>
      )}
      {moreFilters}
      {(onRefresh || tools) && (
        <span className={s.phoneTools}>
          {onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />}
          {tools}
        </span>
      )}
      {filtered && onReset && !hasPanel && <Button type="link" onClick={onReset}>{msg.common.reset}</Button>}
      {actions && !bottom && <span className={s.phoneActions}>{actions}</span>}
      {actions && bottom && createPortal(<div className={s.bottomBar} role="group" aria-label={msg.common.pageActions}>{actions}</div>, document.body)}
      {hasPanel && (
        <Drawer
          open={open}
          placement="bottom"
          title={msg.common.filter}
          onClose={() => setOpen(false)}
          size="auto"
          className={s.sheet}
          footer={
            <Flex gap={8}>
              {onReset && <Button className={s.sheetButton} disabled={!filtered} onClick={onReset}>{msg.common.reset}</Button>}
              <Button className={s.sheetButton} type="primary" onClick={() => setOpen(false)}>{msg.common.filterDone}</Button>
            </Flex>
          }
        >
          <Flex vertical gap={16}>
            {filters.map(({ key, ...f }) => (
              <Flex key={key} vertical gap={4}>
                {label(f.label)}
                <FilterSelect {...f} block />
              </Flex>
            ))}
            {moreFields.map((f) => (
              <Flex key={f.key} vertical gap={4}>
                {label(f.label)}
                {f.node}
              </Flex>
            ))}
            {children}
          </Flex>
        </Drawer>
      )}
    </div>
  );
}

export function Toolbar(props: ToolbarProps) {
  const phone = usePhone();
  if (phone && !props.batch) return <PhoneToolbar {...props} />;
  return <WideToolbar {...props} phone={phone} />;
}

function WideToolbar({ search, filters = [], moreFilters, moreFields = [], filtered, onReset, updatedAt, onRefresh, refreshing, tools, actions, children, batch, inset, phone }: ToolbarProps & { phone: boolean }) {
  const barRef = useRef<HTMLDivElement>(null);
  const rightRef = useRef<HTMLDivElement>(null);
  const width = useElementWidth(barRef);
  const rightWidth = useElementWidth(rightRef);
  // 搜索框、其他控件、重置按钮、两侧内边距和两组之间的间距
  const fixed = (inset ? 24 : 48) + 24 + (search ? (search.width ?? SEARCH_WIDTH) + GAP : 0) + Children.count(children) * CHILD_WIDTH + (moreFilters ? 40 : 0) + (moreFields.length ? MORE_WIDTH + GAP : 0) + (filtered && onReset ? 64 : 0);
  const fitted = useInlineFilters(width, rightWidth, filters, fixed, moreFields.length > 0);
  // 手机上（3.6）只在批量模式走到这里：批量操作占满第一行，刷新和工具靠右
  // 只有一个下拉筛选，或页面自带“更多筛选”时不收：收起来只会多出一个“更多筛选”按钮（两个同名按钮更糟）
  const inline = phone ? (filters.length <= 1 || moreFilters ? filters.length : 0) : fitted;
  const shown = filters.slice(0, inline);
  const folded = filters.slice(inline);
  const cls = [s.bar, batch && s.batch, inset && s.inset, phone && s.phone].filter(Boolean).join(" ");
  return (
    <div ref={barRef} className={cls} role="toolbar">
      <Flex align="center" gap={GAP} className={s.left}>
        {batch ? (
          <BatchGroup {...batch} available={phone ? width - 32 : width ? width - rightWidth - 48 - 16 : 0} />
        ) : (
          <>
            {search && (phone ? <div className={s.search}><SearchInput {...search} width="100%" /></div> : <SearchInput {...search} />)}
            {shown.map(({ key, ...f }) => <FilterSelect key={key} {...f} />)}
            {(folded.length > 0 || moreFields.length > 0) && <MoreFilters filters={folded} fields={moreFields} />}
            {moreFilters}
            {children}
            {filtered && onReset && <Button type="link" onClick={onReset}>{msg.common.reset}</Button>}
          </>
        )}
      </Flex>
      <Flex ref={rightRef} align="center" gap={GAP} className={s.right}>
        {!phone && <UpdatedAt at={updatedAt} />}
        {(onRefresh || tools) && <span className={s.tools}>
          {onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />}
          {tools}
        </span>}
        {actions && !batch && (
          <>
            {/* 分隔线只隔开左边的更新时间、刷新和工具；左边什么都没有时不画，免得动作前面孤零零一条竖线 */}
            {((!phone && !!updatedAt) || onRefresh || tools) && <Divider orientation="vertical" className={s.divider} />}
            <span className={s.actions}>{actions}</span>
          </>
        )}
      </Flex>
    </div>
  );
}
