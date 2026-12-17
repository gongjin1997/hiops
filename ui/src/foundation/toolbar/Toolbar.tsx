// 工具栏与筛选（DESIGN.md 5.3）：左边搜索框、下拉筛选、更多筛选、重置；右边更新时间、刷新、表格设置 | 页面级操作。
// 没有“查询”按钮：筛选即时生效，全部写进查询串（useListState）。工具栏始终一行：放不下的筛选自动收进“更多筛选”。
import { Children, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Badge, Button, Divider, Flex, Input, Popover, Select, Typography } from "antd";
import { ListFilter, RefreshCw, Search } from "lucide-react";
import { formatTime, timeHint } from "@/lib/format";
import { useDisplayTimezone } from "@/lib/format/site";
import { useElementWidth } from "@/lib/compat/useElementWidth";
import { msg } from "@/i18n";
import { IconButton } from "../display/IconButton";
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
}

export interface ToolbarProps {
  search?: { value: string; onChange: (v: string) => void; placeholder: string; width?: number };
  /** 下拉筛选：按顺序排，放不下的收进“更多筛选” */
  filters?: FilterDef[];
  /** 自定义的更多筛选（气泡卡片或抽屉由调用方提供） */
  moreFilters?: ReactNode;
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
export function FilterSelect({ label, options, value, onChange, width = FILTER_WIDTH, loading, showSearch, block }: Omit<FilterDef, "key"> & { block?: boolean }) {
  return (
    <Select
      style={{ width: block ? "100%" : width }}
      placeholder={label}
      aria-label={label}
      allowClear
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
function MoreFilters({ filters }: { filters: FilterDef[] }) {
  const active = filters.filter((f) => f.value).length;
  const content = (
    <Flex vertical gap={12} className={s.more}>
      {filters.map(({ key, ...f }) => (
        <Flex key={key} vertical gap={4}>
          <Typography.Text type="secondary" className={s.moreLabel}>{f.label}</Typography.Text>
          <FilterSelect {...f} block />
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

export function RefreshButton({ onRefresh, refreshing }: { onRefresh: () => void; refreshing?: boolean }) {
  return (
    <IconButton
      label={msg.common.refresh}
      icon={<RefreshCw size={16} aria-hidden className={refreshing ? "hi-spin" : undefined} />}
      onClick={onRefresh}
    />
  );
}

/** 一行放得下几个下拉筛选：按工具栏的实际宽度算，量不到（测试环境）时全部显示。 */
function useInlineFilters(width: number, rightWidth: number, filters: FilterDef[], fixed: number): number {
  return useMemo(() => {
    if (!width || filters.length === 0) return filters.length;
    const available = width - rightWidth - fixed;
    const widths = filters.map((f) => (f.width ?? FILTER_WIDTH) + GAP);
    if (widths.reduce((a, b) => a + b, 0) <= available) return filters.length;
    let used = MORE_WIDTH + GAP;
    let n = 0;
    while (n < widths.length && used + widths[n] <= available) used += widths[n++];
    return n;
  }, [width, rightWidth, filters, fixed]);
}

export function Toolbar({ search, filters = [], moreFilters, filtered, onReset, updatedAt, onRefresh, refreshing, tools, actions, children }: ToolbarProps) {
  const barRef = useRef<HTMLDivElement>(null);
  const rightRef = useRef<HTMLDivElement>(null);
  const width = useElementWidth(barRef);
  const rightWidth = useElementWidth(rightRef);
  // 搜索框、其他控件、重置按钮、两侧内边距和两组之间的间距
  const fixed = 48 + 24 + (search ? (search.width ?? SEARCH_WIDTH) + GAP : 0) + Children.count(children) * CHILD_WIDTH + (moreFilters ? 40 : 0) + (filtered && onReset ? 64 : 0);
  const inline = useInlineFilters(width, rightWidth, filters, fixed);
  const shown = filters.slice(0, inline);
  const folded = filters.slice(inline);
  return (
    <div ref={barRef} className={s.bar} role="toolbar">
      <Flex align="center" gap={GAP} className={s.left}>
        {search && <SearchInput {...search} />}
        {shown.map(({ key, ...f }) => <FilterSelect key={key} {...f} />)}
        {folded.length > 0 && <MoreFilters filters={folded} />}
        {moreFilters}
        {children}
        {filtered && onReset && <Button type="link" onClick={onReset}>{msg.common.reset}</Button>}
      </Flex>
      <Flex ref={rightRef} align="center" gap={GAP} className={s.right}>
        <UpdatedAt at={updatedAt} />
        {onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />}
        {tools}
        {actions && (
          <>
            <Divider orientation="vertical" className={s.divider} />
            {actions}
          </>
        )}
      </Flex>
    </div>
  );
}
