// 工具栏与筛选（DESIGN.md 5.9）：搜索框、下拉筛选、更多筛选、重置……更新时间、刷新、表格设置、视图切换 | 页面级操作。
// 没有“查询”按钮：筛选即时生效；全部写进查询串（useListState）。
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Input, Select } from "antd";
import { RefreshCw, Search } from "lucide-react";
import { formatTime, timeHint } from "@/lib/format";
import { useDisplayTimezone } from "@/lib/format/site";
import { msg } from "@/i18n";
import { IconButton, LinkButton } from "@/components/IconButton/IconButton";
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
  filters?: FilterDef[];
  /** 更多筛选：图标按钮（气泡卡片或抽屉由调用方提供） */
  moreFilters?: ReactNode;
  filtered?: boolean;
  onReset?: () => void;
  /** 数据最后更新时间（毫秒） */
  updatedAt?: number;
  onRefresh?: () => void;
  refreshing?: boolean;
  /** 表格设置、视图切换等右侧的工具 */
  tools?: ReactNode;
  /** 页面级操作：默认按钮不超过 2 个，主按钮在最右 */
  actions?: ReactNode;
  children?: ReactNode;
}

/** 搜索框：回车或停止输入 300ms 后生效；输入法组合输入期间不触发。 */
export function SearchInput({ value, onChange, placeholder, width = 280 }: { value: string; onChange: (v: string) => void; placeholder: string; width?: number | "100%" }) {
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
export function FilterSelect({ label, options, value, onChange, width = 148, loading, showSearch }: Omit<FilterDef, "key">) {
  return (
    <Select
      style={{ width }}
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

/** “更新于 14:32:08”。 */
export function UpdatedAt({ at }: { at?: number }) {
  const zone = useDisplayTimezone();
  if (!at) return null;
  return <span className={s.updated} title={timeHint(at, zone)}>{msg.common.updatedAt(formatTime(at, zone).slice(-8))}</span>;
}

export function RefreshButton({ onRefresh, refreshing }: { onRefresh: () => void; refreshing?: boolean }) {
  return (
    <IconButton
      label={msg.common.refresh}
      icon={<RefreshCw size={16} aria-hidden className={refreshing ? s.spin : undefined} />}
      onClick={onRefresh}
    />
  );
}

export function ToolbarDivider() {
  return <span className={s.vsep} aria-hidden />;
}

export function Toolbar({ search, filters, moreFilters, filtered, onReset, updatedAt, onRefresh, refreshing, tools, actions, children }: ToolbarProps) {
  return (
    <div className={s.bar} role="toolbar">
      <div className={s.left}>
        {search && <SearchInput {...search} />}
        {filters?.map(({ key, ...f }) => <FilterSelect key={key} {...f} />)}
        {moreFilters}
        {filtered && onReset && <LinkButton className={s.reset} onClick={onReset}>{msg.common.reset}</LinkButton>}
        {children}
      </div>
      <div className={s.right}>
        <UpdatedAt at={updatedAt} />
        {onRefresh && <RefreshButton onRefresh={onRefresh} refreshing={refreshing} />}
        {tools}
        {actions && (
          <>
            <ToolbarDivider />
            {actions}
          </>
        )}
      </div>
    </div>
  );
}
