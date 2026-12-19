// 展开行（DESIGN.md 5.6 第 7 条）：展开箭头在名称前，按钮名称写清展开什么、展开的是哪一行，读屏能听到“展开计划明细 · web-01”。
import type { ReactNode } from "react";
import type { TableProps } from "antd";
import { ChevronDown, ChevronRight } from "lucide-react";
import { IconButton } from "../display/IconButton";
import s from "./dataTable.module.css";

export function rowExpansion<T>({ show, hide, name, render }: {
  /** 收起时按钮的名称，如“展开计划明细” */
  show: string;
  /** 展开时按钮的名称，如“收起计划明细” */
  hide: string;
  /** 这一行的名字，跟在按钮名称后面 */
  name: (row: T) => string;
  render: (row: T) => ReactNode;
}): NonNullable<TableProps<T>["expandable"]> {
  return {
    columnWidth: 48,
    expandIcon: ({ expanded, record, onExpand }) => (
      <span className={s.expand}>
        <IconButton
          size="small"
          label={(expanded ? hide : show) + " · " + name(record)}
          aria-expanded={!!expanded}
          icon={expanded ? <ChevronDown size={16} aria-hidden /> : <ChevronRight size={16} aria-hidden />}
          onClick={(e) => onExpand(record, e)}
        />
      </span>
    ),
    expandedRowRender: (row) => render(row),
  };
}
