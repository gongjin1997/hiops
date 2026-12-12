// 侧栏列表（DESIGN.md 5.12、P2 主从页）：分栏卡片左栏里的一列可选项，所有主从页共用一个样子。
// 顶部：可选的分段控制器或下拉（切换层级），下面是撑满的搜索框；中间单独滚动；底部固定一个“新建…”。
// 选中项 fill-selected 底、600；悬停 fill-2；项的增删改放在项自己的“更多”菜单里，不放右栏。
import type { ReactNode } from "react";
import { Button, Dropdown } from "antd";
import { MoreHorizontal, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { actionMenuItems, type RowActionDef } from "@/components/DataTable/DataTable";
import { SearchInput } from "@/components/Toolbar/Toolbar";
import s from "./sideList.module.css";

export interface SideItem {
  key: string;
  label: ReactNode;
  /** 第二行说明，单行省略 */
  hint?: ReactNode;
  /** 右端计数或版本号 */
  count?: ReactNode;
  /** 悬停提示（名称被截断时看全称） */
  title?: string;
  /** 项的“更多”菜单：编辑、删除等（禁用项必须写原因，显示在名称下面） */
  menu?: (RowActionDef | false | null | undefined)[];
}

export interface SideGroup {
  label?: ReactNode;
  items: SideItem[];
  /** 这一组没有项时的一句话 */
  empty?: ReactNode;
}

export interface SideListProps {
  /** 列表的可读名称（读屏） */
  label: string;
  /** 顶部的层级切换：撑满的分段控制器或下拉 */
  head?: ReactNode;
  search?: { value: string; onChange: (v: string) => void; placeholder: string };
  groups: SideGroup[];
  selected: string | undefined;
  onSelect: (key: string) => void;
  /** 没有任何项时的一句话（不再放第二个大空态） */
  empty?: ReactNode;
  /** 底部固定的新建按钮 */
  create?: { label: string; onClick: () => void };
}

export function SideList({ label, head, search, groups, selected, onSelect, empty, create }: SideListProps) {
  const total = groups.reduce((n, g) => n + g.items.length, 0);
  return (
    <div className={s.root}>
      {(head || search) && (
        <div className={s.head}>
          {head}
          {search && <SearchInput value={search.value} onChange={search.onChange} placeholder={search.placeholder} width="100%" />}
        </div>
      )}
      <div className={s.scroll}>
        {total === 0 && empty ? <p className={s.empty}>{empty}</p> : null}
        {groups.map((g, gi) =>
          g.items.length === 0 ? (
            g.empty && total > 0 ? <p key={gi} className={s.empty}>{g.empty}</p> : null
          ) : (
            <div key={gi}>
              {g.label && <div className={s.group}>{g.label}</div>}
              <ul className={s.list} aria-label={typeof g.label === "string" ? g.label : label}>
                {g.items.map((it) => {
                  const on = it.key === selected;
                  const menu = it.menu ? actionMenuItems(it.menu) : [];
                  return (
                    <li key={it.key} className={[s.item, on ? s.on : "", menu.length ? s.hasMenu : ""].join(" ")}>
                      <button type="button" className={s.main} aria-current={on ? "true" : undefined} title={it.title} onClick={() => onSelect(it.key)}>
                        <span className={s.text}>
                          <span className={s.label}>{it.label}</span>
                          {it.hint && <span className={s.hint}>{it.hint}</span>}
                        </span>
                        {it.count !== undefined && <span className={s.count}>{it.count}</span>}
                      </button>
                      {menu.length > 0 && (
                        <Dropdown menu={{ items: menu }} trigger={["click"]} placement="bottomRight">
                          <button type="button" className={s.more} aria-label={msg.common.moreOf(typeof it.label === "string" ? it.label : it.key)}>
                            <MoreHorizontal size={16} aria-hidden />
                          </button>
                        </Dropdown>
                      )}
                    </li>
                  );
                })}
              </ul>
            </div>
          ),
        )}
      </div>
      {create && (
        <div className={s.foot}>
          <Button block icon={<Plus size={16} aria-hidden />} onClick={create.onClick}>
            {create.label}
          </Button>
        </div>
      )}
    </div>
  );
}
