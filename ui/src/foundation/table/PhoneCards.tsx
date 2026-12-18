// 手机上的数据表格（DESIGN.md 5.6、3.6）：表格换成一列卡片，一行数据一张卡。
// 卡片头是首列（对象名称），下面按列的顺序一行一项“列名 值”，项多时先显示前几项；最下面一行是行内操作和“另有 N 项”。
// 用的还是页面给表格的列定义和渲染函数，业务页面不用为手机另写一套。
import { useState, type Key, type ReactNode } from "react";
import { Button, Checkbox } from "antd";
import { ChevronDown, ChevronUp } from "lucide-react";
import type { TableProps } from "antd";
import { msg } from "@/i18n";
import { columnLabel, isActionColumn, type Column } from "./columns";
import s from "./phoneCards.module.css";

/** 卡片上先显示的项数（不含名称和操作），其余收起 */
export const CARD_FIELDS = 4;

const valueOf = <T,>(row: T, c: Column<T>): unknown => {
  const path = c.dataIndex;
  if (path === undefined || path === null) return undefined;
  const keys = Array.isArray(path) ? path : [path];
  let v: unknown = row;
  for (const k of keys) v = v == null ? undefined : (v as Record<string | number, unknown>)[k as string | number];
  return v;
};

const cellOf = <T,>(c: Column<T>, row: T, index: number): ReactNode => {
  const v = valueOf(row, c);
  if (c.render) {
    const out = c.render(v, row, index) as unknown;
    // render 也可以返回 { children, props }（合并单元格的写法），卡片里只取内容
    if (out && typeof out === "object" && "children" in (out as object) && "props" in (out as object)) return (out as { children: ReactNode }).children;
    return out as ReactNode;
  }
  return v == null || v === "" ? msg.common.empty : (v as ReactNode);
};

export interface PhoneCardsProps<T> {
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  loading: boolean;
  empty: ReactNode;
  selection?: { selected: Key[]; onChange: (keys: Key[]) => void; disabled?: (row: T) => boolean };
  expandable?: TableProps<T>["expandable"];
  rowClassName?: (row: T) => string;
  onRow?: TableProps<T>["onRow"];
  ariaLabel?: string;
}

function Card<T>({ row, index, columns, rowKey, selection, expandable, rowClassName, onRow }: Omit<PhoneCardsProps<T>, "rows" | "loading" | "empty" | "ariaLabel"> & { row: T; index: number }) {
  const [open, setOpen] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const title = columns.find((c) => !isActionColumn(c));
  const action = columns.find(isActionColumn);
  const fields = columns.filter((c) => c !== title && c !== action);
  const shown = open ? fields : fields.slice(0, CARD_FIELDS);
  const key = rowKey(row);
  const handlers = onRow?.(row, index) ?? {};
  const checked = selection?.selected.includes(key) ?? false;
  const canExpand = !!expandable?.expandedRowRender && (expandable.rowExpandable?.(row) ?? true);
  const extra = rowClassName?.(row);
  return (
    <li className={[s.card, handlers.onClick && s.clickable, checked && s.checked, extra].filter(Boolean).join(" ")} onClick={handlers.onClick as never} data-row-key={key}>
      <div className={s.head}>
        {selection && (
          <Checkbox
            className={s.check}
            checked={checked}
            disabled={selection.disabled?.(row)}
            onClick={(e) => e.stopPropagation()}
            onChange={(e) => selection.onChange(e.target.checked ? [...selection.selected, key] : selection.selected.filter((k) => k !== key))}
            aria-label={msg.common.selectRow}
          />
        )}
        <div className={s.title}>{title ? cellOf(title, row, index) : key}</div>
      </div>
      {shown.length > 0 && (
        <dl className={s.fields}>
          {shown.map((c) => (
            <div key={c.key} className={s.field}>
              <dt>{columnLabel(c)}</dt>
              <dd>{cellOf(c, row, index)}</dd>
            </div>
          ))}
        </dl>
      )}
      {(action || fields.length > CARD_FIELDS || canExpand) && (
        <div className={s.foot} onClick={(e) => e.stopPropagation()}>
          {action && <div className={s.ops}>{cellOf(action, row, index)}</div>}
          {fields.length > CARD_FIELDS && (
            <Button type="link" size="small" onClick={() => setOpen(!open)} icon={open ? <ChevronUp size={14} aria-hidden /> : <ChevronDown size={14} aria-hidden />} iconPlacement="end" aria-expanded={open}>
              {open ? msg.common.collapseFields : msg.common.moreFields(fields.length - CARD_FIELDS)}
            </Button>
          )}
          {canExpand && (
            <Button type="link" size="small" onClick={() => setExpanded(!expanded)} aria-expanded={expanded}>
              {expanded ? msg.common.collapseDetail : msg.common.expandDetail}
            </Button>
          )}
        </div>
      )}
      {canExpand && expanded && <div className={s.expanded}>{expandable!.expandedRowRender!(row, index, 0, true)}</div>}
    </li>
  );
}

export function PhoneCards<T>(props: PhoneCardsProps<T>) {
  const { rows, loading, empty, selection, rowKey, ariaLabel } = props;
  if (loading) {
    return (
      <ul className={s.list} aria-busy="true" aria-label={ariaLabel}>
        {[0, 1, 2].map((i) => (
          <li key={i} className={s.card}>
            <span className={s.skeleton} style={{ width: "55%" }} />
            <span className={s.skeleton} style={{ width: "80%" }} />
            <span className={s.skeleton} style={{ width: "40%" }} />
          </li>
        ))}
      </ul>
    );
  }
  if (rows.length === 0) return <div className={s.empty}>{empty}</div>;
  const selectable = selection ? rows.filter((r) => !selection.disabled?.(r)).map(rowKey) : [];
  const all = selectable.length > 0 && selectable.every((k) => selection!.selected.includes(k));
  const some = selectable.some((k) => selection!.selected.includes(k));
  return (
    <>
      {selection && selectable.length > 0 && (
        <div className={s.selectAll}>
          <Checkbox
            checked={all}
            indeterminate={!all && some}
            onChange={(e) => selection.onChange(e.target.checked ? Array.from(new Set([...selection.selected, ...selectable])) : selection.selected.filter((k) => !selectable.includes(String(k))))}
          >
            {msg.common.selectPage}
          </Checkbox>
        </div>
      )}
      <ul className={s.list} aria-label={ariaLabel}>
        {rows.map((row, i) => <Card key={rowKey(row)} row={row} index={i} {...props} />)}
      </ul>
    </>
  );
}
