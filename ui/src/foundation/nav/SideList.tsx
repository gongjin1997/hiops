// 侧栏列表（DESIGN.md 5.9、P2 主从页）：分栏卡片左栏里的一列可选项，所有主从页共用一个样子。
// 顶部：可选的分段控制器或下拉（切换层级），下面是撑满的搜索框；中间单独滚动；底部固定一个“新建…”。
// 选中项 fill-selected 底、600；悬停 fill-2；项的增删改放在项自己的“更多”菜单里，不放右栏。
import { useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { Button, Drawer, Dropdown } from "antd";
import { ChevronDown, MoreHorizontal, Plus } from "lucide-react";
import { usePhone } from "@/lib/compat/useMedia";
import { msg } from "@/i18n";
import { actionMenuItems, type RowActionDef } from "../table/RowActions";
import { SearchInput } from "../toolbar/Toolbar";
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

// 一个实例只管理自己的触发器和弹层，菜单项的执行仍交给 Dropdown。
function ActionMenu({ label, items, onOpen }: { label: string; items: ReturnType<typeof actionMenuItems>; onOpen: (open: boolean) => void }) {
  const id = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);

  function move(menu: HTMLElement, key: string) {
    const enabled = Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"]:not([aria-disabled="true"])'));
    if (!enabled.length || (key !== "ArrowDown" && key !== "ArrowUp")) {
      menu.focus({ preventScroll: true });
      return;
    }
    const current = enabled.findIndex((item) => item === document.activeElement);
    const down = key === "ArrowDown";
    const next = current < 0
      ? (down ? 0 : enabled.length - 1)
      : (current + (down ? 1 : -1) + enabled.length) % enabled.length;
    enabled[next].focus({ preventScroll: true });
  }

  function keys(e: KeyboardEvent<HTMLElement>) {
    if (e.nativeEvent.isComposing || e.altKey || e.ctrlKey || e.metaKey) return;
    const arrow = e.key === "ArrowDown" || e.key === "ArrowUp";
    const activate = e.key === "Enter" || e.key === " ";
    if (open && e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      trigger.current?.focus({ preventScroll: true });
      setOpen(false);
    } else if (activate && e.repeat) {
      e.preventDefault();
      e.stopPropagation();
    } else if (!open && e.currentTarget === trigger.current && (arrow || activate)) {
      e.preventDefault();
      // 在首键事件内完成展开和定位，避免下一键到达时仍停在触发按钮。
      flushSync(() => setOpen(true));
      const menu = document.getElementById(id);
      if (menu && document.activeElement === trigger.current) move(menu, e.key);
    } else if (open && arrow) {
      e.preventDefault();
      e.stopPropagation();
      const menu = document.getElementById(id);
      if (menu) move(menu, e.key);
    }
  }

  return (
    <Dropdown
      open={open}
      onOpenChange={(next) => { setOpen(next); onOpen(next); }}
      menu={{
        items,
        id,
        tabIndex: -1,
        "aria-label": label,
        onKeyDownCapture: keys,
        onClick: ({ domEvent }) => {
          if (domEvent.type !== "keydown") return;
          // 不让同一次回车再点击获得焦点的按钮。动作已转移焦点时不抢回。
          domEvent.preventDefault();
          if (document.getElementById(id)?.contains(document.activeElement)) {
            trigger.current?.focus({ preventScroll: true });
          }
        },
      }}
      classNames={{ menu: s.menu }}
      trigger={["click"]}
      placement="bottomRight"
    >
      <button
        type="button"
        ref={trigger}
        className={s.more}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onKeyDown={keys}
      >
        <MoreHorizontal size={16} aria-hidden />
      </button>
    </Dropdown>
  );
}

/** 侧栏列表。手机上（3.6）不再占半屏：收成一行“列表名 当前项 ▾”，点开从底部升起完整列表，选一项就收回。 */
export function SideList(props: SideListProps) {
  const phone = usePhone();
  const [open, setOpen] = useState(false);
  if (!phone) return <SideListBody {...props} />;
  const { label, groups, selected, onSelect, create } = props;
  const current = groups.flatMap((g) => g.items).find((it) => it.key === selected);
  return (
    <>
      <button type="button" className={s.picker} onClick={() => setOpen(true)} aria-haspopup="dialog">
        <span className={s.pickerLabel}>{label}</span>
        <span className={s.pickerValue}>{current?.label ?? msg.common.choose}</span>
        {current?.count !== undefined && <span className={s.count}>{current.count}</span>}
        <ChevronDown size={16} aria-hidden className={s.pickerIcon} />
      </button>
      <Drawer open={open} placement="bottom" title={label} onClose={() => setOpen(false)} size="auto" styles={{ body: { padding: 0 } }}>
        <div className={s.sheet}>
          <SideListBody
            {...props}
            onSelect={(key) => { onSelect(key); setOpen(false); }}
            create={create && { ...create, onClick: () => { setOpen(false); create.onClick(); } }}
          />
        </div>
      </Drawer>
    </>
  );
}

function SideListBody({ label, head, search, groups, selected, onSelect, empty, create }: SideListProps) {
  const [menuKey, setMenuKey] = useState<string>();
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
                    <li key={it.key} className={[s.item, on ? s.on : "", menu.length ? s.hasMenu : "", menuKey === it.key ? s.menuOpen : ""].join(" ")}>
                      <button type="button" className={s.main} aria-current={on ? "true" : undefined} title={it.title} onClick={() => onSelect(it.key)}>
                        <span className={s.text}>
                          <span className={s.label}>{it.label}</span>
                          {it.hint && <span className={s.hint}>{it.hint}</span>}
                        </span>
                        {it.count !== undefined && <span className={s.count}>{it.count}</span>}
                      </button>
                      {menu.length > 0 && (
                        <ActionMenu items={menu} label={msg.common.moreOf(typeof it.label === "string" ? it.label : it.key)}
                          onOpen={(next) => setMenuKey((prev) => (next ? it.key : prev === it.key ? undefined : prev))} />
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
