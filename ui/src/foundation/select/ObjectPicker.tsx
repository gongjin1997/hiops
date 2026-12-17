// 对象选择器（DESIGN.md 5.5）：要看多列信息才能选、或一次选很多个（主机、节点、成员、组件）时，
// 字段显示已选的摘要，点“选择”在抽屉里用数据表格挑（搜索、筛选、分页、勾选），确定后带回。
import { useState, type Key, type ReactNode } from "react";
import { Button, Drawer, Flex, Tag, Typography } from "antd";
import { msg } from "@/i18n";
import { DataTable, type DataTableProps } from "../table/DataTable";
import s from "./select.module.css";

export interface ObjectPickerProps<T> {
  /** 抽屉标题，如“选择主机” */
  title: ReactNode;
  /** 已选的 id */
  value: string[];
  onChange: (ids: string[], rows: T[]) => void;
  /** 已选项在字段里的显示名 */
  labelOf: (id: string) => ReactNode;
  /** 抽屉里的表格：列、数据、查询、工具栏、分页（selection 由选择器提供） */
  table: Omit<DataTableProps<T>, "selection" | "variant" | "id">;
  /** 只能选一个 */
  single?: boolean;
  /** 不可勾选的行 */
  rowDisabled?: (row: T) => boolean;
  disabled?: boolean;
  /** 字段里最多列出几个已选项，其余显示“等 N 项” */
  maxTags?: number;
  placeholder?: ReactNode;
  /** 抽屉宽度：默认 960 */
  size?: 720 | 960;
}

export function ObjectPicker<T extends object>({ title, value, onChange, labelOf, table, single, rowDisabled, disabled, maxTags = 6, placeholder, size = 960 }: ObjectPickerProps<T>) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<Key[]>([]);
  const [rows, setRows] = useState<Map<string, T>>(new Map());
  const rowKey = table.rowKey;

  const start = () => {
    setDraft(value);
    setOpen(true);
  };
  const remember = (keys: Key[]) => {
    const next = new Map(rows);
    for (const row of table.data ?? []) if (keys.includes(rowKey(row))) next.set(rowKey(row), row);
    setRows(next);
    return next;
  };
  const confirm = () => {
    const known = remember(draft);
    const ids = draft.map(String);
    onChange(ids, ids.map((id) => known.get(id)).filter((r): r is T => !!r));
    setOpen(false);
  };
  const shown = value.slice(0, maxTags);

  return (
    <>
      <Flex align="center" gap={8} wrap className={s.picked}>
        {value.length === 0 ? (
          <Typography.Text type="secondary">{placeholder ?? msg.common.noOptions}</Typography.Text>
        ) : (
          <>
            {shown.map((id) => (
              <Tag
                key={id}
                closable={!disabled}
                onClose={(e) => {
                  e.preventDefault();
                  const ids = value.filter((v) => v !== id);
                  onChange(ids, ids.map((v) => rows.get(v)).filter((r): r is T => !!r));
                }}
              >
                {labelOf(id)}
              </Tag>
            ))}
            {value.length > shown.length && <Typography.Text type="secondary">{msg.common.select.picked(value.length)}</Typography.Text>}
          </>
        )}
        <Button size="small" disabled={disabled} onClick={start}>{msg.common.select.pick}</Button>
      </Flex>
      <Drawer
        open={open}
        title={title}
        size={size}
        onClose={() => setOpen(false)}
        destroyOnHidden
        styles={{ body: { padding: 0, display: "flex", flexDirection: "column" } }}
        footer={
          <Flex align="center" justify="flex-end" gap={8}>
            <Typography.Text type="secondary" className={s.pickedCount}>{msg.common.select.picked(draft.length)}</Typography.Text>
            <Button onClick={() => setOpen(false)}>{msg.common.cancel}</Button>
            <Button type="primary" onClick={confirm}>{msg.common.ok}</Button>
          </Flex>
        }
      >
        <DataTable<T>
          {...table}
          variant="bare"
          selection={{
            selected: draft,
            onChange: (keys) => {
              const next = single ? keys.slice(-1) : keys;
              remember(next);
              setDraft(next);
            },
            actions: [],
            disabled: rowDisabled,
          }}
        />
      </Drawer>
    </>
  );
}
