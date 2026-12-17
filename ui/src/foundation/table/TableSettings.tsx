// 表格设置（DESIGN.md 5.6）：行高（紧凑 36、标准 44、宽松 52）和列设置（显示哪些列、列的顺序）。
// 偏好按表格 id 存在本机；首列（对象名称）和操作列固定显示、固定位置，不出现在可调整的列表里。
import { useId, useState, type DragEvent, type KeyboardEvent } from "react";
import { Button, Checkbox, Flex, Popover, Radio, Typography } from "antd";
import { Columns3Cog, GripVertical, Rows3 } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "../display/IconButton";
import { columnLabel, type Column, type ResolvedColumns } from "./columns";
import { DENSITIES, type Density } from "./prefs";
import s from "./dataTable.module.css";

const DENSITY_LABEL: Record<Density, string> = {
  compact: msg.common.densityCompact,
  default: msg.common.densityStandard,
  loose: msg.common.densityLoose,
};

/** 行高：紧凑、标准、宽松。用单选组而不是菜单：读屏能念出当前是哪一档，方向键切换，选了立即生效。 */
export function DensityMenu({ value, onChange }: { value: Density; onChange: (d: Density) => void }) {
  const content = (
    <Radio.Group
      aria-label={msg.common.rowHeight}
      orientation="vertical"
      value={value}
      onChange={(e) => onChange(e.target.value as Density)}
      options={DENSITIES.map((d) => ({ value: d, label: DENSITY_LABEL[d] }))}
      className={s.densityMenu}
    />
  );
  return (
    <Popover trigger="click" placement="bottomRight" content={content} arrow={false}>
      <IconButton label={msg.common.rowHeight} icon={<Rows3 size={16} aria-hidden />} />
    </Popover>
  );
}

interface ColumnMenuProps<T> {
  resolved: ResolvedColumns<T>;
  onToggle: (key: string, shown: boolean) => void;
  onMove: (order: string[]) => void;
  onReset: () => void;
}

/** 列设置：勾选显示的列，拖动（或 Alt+↑/↓）调整顺序，“恢复默认”清掉本机的设置。 */
export function ColumnMenu<T>({ resolved, onToggle, onMove, onReset }: ColumnMenuProps<T>) {
  const [dragging, setDragging] = useState<string>();
  const hintId = useId();
  const movable = resolved.ordered.filter((c) => resolved.adjustable(c.key));
  const order = movable.map((c) => c.key);
  const shown = movable.filter((c) => resolved.isVisible(c.key)).length;

  const move = (key: string, to: number) => {
    const from = order.indexOf(key);
    if (from < 0 || to < 0 || to >= order.length || from === to) return;
    const next = [...order];
    next.splice(from, 1);
    next.splice(to, 0, key);
    onMove(next);
  };
  const onKey = (key: string) => (e: KeyboardEvent) => {
    if (!e.altKey || (e.key !== "ArrowUp" && e.key !== "ArrowDown")) return;
    e.preventDefault();
    move(key, order.indexOf(key) + (e.key === "ArrowUp" ? -1 : 1));
  };
  const onDrop = (key: string) => (e: DragEvent) => {
    e.preventDefault();
    if (dragging) move(dragging, order.indexOf(key));
    setDragging(undefined);
  };

  const content = (
    <Flex vertical className={s.columnMenu}>
      <Flex align="center" justify="space-between" gap={8} className={s.columnMenuHead}>
        <Typography.Text type="secondary">{msg.common.columnsShown(shown, movable.length)}</Typography.Text>
        <Button type="link" size="small" onClick={onReset}>{msg.common.restoreDefault}</Button>
      </Flex>
      <ul className={s.columnList} aria-label={msg.common.columnSettings} aria-describedby={hintId}>
        {resolved.ordered.map((c: Column<T>) => {
          const adjustable = resolved.adjustable(c.key);
          return (
            <li
              key={c.key}
              className={[s.columnItem, dragging === c.key ? s.columnDragging : ""].join(" ")}
              draggable={adjustable}
              onDragStart={adjustable ? (e) => { e.dataTransfer.effectAllowed = "move"; setDragging(c.key); } : undefined}
              onDragOver={adjustable && dragging ? (e) => e.preventDefault() : undefined}
              onDrop={adjustable ? onDrop(c.key) : undefined}
              onDragEnd={() => setDragging(undefined)}
            >
              <span className={adjustable ? s.columnGrip : s.columnGripOff} aria-hidden>
                <GripVertical size={14} />
              </span>
              <Checkbox
                checked={resolved.isVisible(c.key)}
                disabled={!adjustable}
                onChange={(e) => onToggle(c.key, e.target.checked)}
                onKeyDown={adjustable ? onKey(c.key) : undefined}
              >
                {columnLabel(c)}
              </Checkbox>
              {!adjustable && <Typography.Text type="secondary" className={s.columnFixed}>{msg.common.columnFixed}</Typography.Text>}
            </li>
          );
        })}
      </ul>
      <Typography.Text type="secondary" className={s.columnHint} id={hintId}>{msg.common.columnMoveHint}</Typography.Text>
    </Flex>
  );

  return (
    <Popover trigger="click" placement="bottomRight" content={content} arrow={false}>
      <IconButton label={msg.common.columnSettings} icon={<Columns3Cog size={16} aria-hidden />} />
    </Popover>
  );
}
