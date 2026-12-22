import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { Button, Dropdown, Spin } from "antd";
import { ChevronDown, ChevronRight, MoreHorizontal, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { actionMenuItems, type RowActionDef } from "../table/RowActions";
import { SearchInput } from "../toolbar/Toolbar";
import side from "./sideList.module.css";
import s from "./sideTree.module.css";

/** 树节点项级“更多”菜单：对齐 SideList / RowActions 的键盘可达与 Esc 回焦同一触发按钮（DESIGN.md 5.9、8.8）。 */
function TreeActionMenu({ label, items, tabIndex, onOpen }: {
  label: string;
  items: ReturnType<typeof actionMenuItems>;
  tabIndex: number;
  onOpen: (open: boolean) => void;
}) {
  const id = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  const escFrame = useRef<number | undefined>(undefined);
  const [open, setOpen] = useState(false);

  const cancelEscFrame = () => {
    if (escFrame.current !== undefined) {
      window.cancelAnimationFrame(escFrame.current);
      escFrame.current = undefined;
    }
  };

  useEffect(() => cancelEscFrame, []);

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
      e.nativeEvent.stopPropagation?.();
      cancelEscFrame();
      trigger.current?.focus({ preventScroll: true });
      setOpen(false);
      onOpen(false);
      escFrame.current = window.requestAnimationFrame(() => {
        escFrame.current = undefined;
        const menu = document.getElementById(id);
        if (menu?.contains(document.activeElement)) {
          trigger.current?.focus({ preventScroll: true });
        }
      });
    } else if (activate && e.repeat) {
      e.preventDefault();
      e.stopPropagation();
    } else if (!open && e.currentTarget === trigger.current && (arrow || activate)) {
      e.preventDefault();
      e.stopPropagation();
      cancelEscFrame();
      flushSync(() => {
        setOpen(true);
        onOpen(true);
      });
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
      onOpenChange={(next) => {
        if (next) cancelEscFrame();
        setOpen(next);
        onOpen(next);
      }}
      menu={{
        items,
        id,
        tabIndex: -1,
        "aria-label": label,
        onKeyDownCapture: keys,
        onClick: ({ domEvent }) => {
          if (domEvent.type !== "keydown") return;
          domEvent.preventDefault();
          if (document.getElementById(id)?.contains(document.activeElement)) {
            trigger.current?.focus({ preventScroll: true });
          }
        },
      }}
      classNames={{ menu: side.menu }}
      trigger={["click"]}
      placement="bottomRight"
    >
      <button
        type="button"
        ref={trigger}
        className={s.more}
        tabIndex={tabIndex}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        aria-label={label}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={keys}
      >
        <MoreHorizontal size={16} aria-hidden />
      </button>
    </Dropdown>
  );
}

export interface TreeItem {
  key: string;
  label: string;
  title?: string;
  keywords?: string;
  count?: number;
  children: TreeItem[];
}

interface SideTreeProps {
  label: string;
  head?: ReactNode;
  placeholder: string;
  root: TreeItem;
  selected: string;
  onSelect: (key: string) => void;
  menu?: (key: string) => RowActionDef[];
  create?: { label: string; onClick: () => void };
  busy?: boolean;
  hidden?: boolean;
  countText?: (n: number) => string;
  noMatch: string;
  notice?: ReactNode;
}

function visibleRows(root: TreeItem, q: string, collapsed: Set<string>) {
  const rows: { node: TreeItem; depth: number; parent?: string; pos: number; size: number; expanded?: boolean }[] = [];
  const keep = new Set<string>();
  function search(node: TreeItem) {
    for (const child of node.children) search(child);
    if (node === root || node.label.toLowerCase().includes(q) || node.keywords?.toLowerCase().includes(q)
      || node.children.some(c => keep.has(c.key))) keep.add(node.key);
  }
  if (q) search(root);
  function visit(nodes: TreeItem[], depth: number, parent?: string) {
    nodes.forEach((node, i) => {
      const children = q ? node.children.filter(c => keep.has(c.key)) : node.children;
      const expanded = children.length ? !collapsed.has(node.key) : undefined;
      rows.push({ node, depth, pos: i + 1, size: nodes.length, parent, expanded });
      if (expanded) visit(children, depth + 1, node.key);
    });
  }
  visit([root], 1);
  return { rows, noResults: !!q && keep.size === 1 };
}

// 扁平可见行同时用于方向键和 aria-level。焦点移动不改变右侧筛选范围。
export function SideTree({ root, label, placeholder, head, selected, onSelect, menu, create, busy, hidden, countText, noMatch, notice }: SideTreeProps) {
  const [search, setSearch] = useState("");
  const [collapsed, setCollapsed] = useState(new Set<string>());
  const [searchCollapsed, setSearchCollapsed] = useState(new Set<string>());
  const [focused, setFocused] = useState(selected);
  const [menuKey, setMenuKey] = useState<string>();
  const refs = useRef(new Map<string, HTMLDivElement>());
  const q = search.trim().toLowerCase();
  const closed = q ? searchCollapsed : collapsed;
  const { rows, noResults } = useMemo(() => visibleRows(root, q, closed), [root, q, closed]);
  const visible = (key: string) => rows.some(r => r.node.key === key);
  const focusKey = visible(focused) ? focused : visible(selected) ? selected : root.key;

  useEffect(() => {
    // 地址恢复、浏览器前进后退和新建成功时展开到选中行。
    const path: string[] = [];
    function find(node: TreeItem): boolean {
      if (node.key === selected) return true;
      if (!node.children.some(find)) return false;
      path.push(node.key);
      return true;
    }
    if (!find(root)) return;
    setCollapsed(prev => path.some(k => prev.has(k)) ? new Set([...prev].filter(k => !path.includes(k))) : prev);
    setFocused(selected);
  }, [selected, root]);
  useEffect(() => {
    refs.current.get(selected)?.scrollIntoView?.({ block: "nearest" });
  }, [selected, root]);

  const focus = (key?: string) => {
    if (!key) return;
    const el = refs.current.get(key);
    el?.focus({ preventScroll: true });
    el?.scrollIntoView?.({ block: "nearest" });
  };
  const toggle = (key: string) => {
    const set = q ? setSearchCollapsed : setCollapsed;
    set(prev => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };
  const keys = (e: KeyboardEvent<HTMLDivElement>, i: number) => {
    if (e.target !== e.currentTarget || e.altKey || e.metaKey || e.ctrlKey || e.nativeEvent.isComposing) return;
    const { node, expanded, parent } = rows[i];
    switch (e.key) {
      case "ArrowDown": focus(rows[i + 1]?.node.key); break;
      case "ArrowUp": focus(rows[i - 1]?.node.key); break;
      case "Home": focus(root.key); break;
      case "End": focus(rows.at(-1)?.node.key); break;
      case "ArrowRight":
        if (expanded === false) toggle(node.key);
        else if (expanded) focus(rows[i + 1]?.node.key);
        break;
      case "ArrowLeft":
        if (expanded) toggle(node.key);
        else focus(parent);
        break;
      case "Enter":
      case " ": onSelect(node.key); break;
      case "ContextMenu":
      case "F10": {
        if (e.key === "F10" && !e.shiftKey) return;
        const button = e.currentTarget.querySelector("button");
        if (!button) return;
        button.focus();
        button.click();
        break;
      }
      default: {
        if ([...e.key].length !== 1) return;
        const ordered = [...rows.slice(i + 1), ...rows.slice(0, i + 1)];
        focus(ordered.find(r => r.node.label.toLowerCase().startsWith(e.key.toLowerCase()))?.node.key);
      }
    }
    e.preventDefault();
    e.stopPropagation();
  };

  return <div className={side.root}>
    <div className={side.head}>
      {head}
      <SearchInput value={search} onChange={v => { setSearch(v); setSearchCollapsed(new Set()); }}
        placeholder={placeholder} width="100%" />
    </div>
    <div className={side.scroll}>
      {notice}
      <div role="tree" hidden={hidden} aria-label={label} aria-busy={!!busy}>
        {rows.map(({ node, depth, pos, size, expanded }, i) => {
          const actions = actionMenuItems(menu?.(node.key) ?? []);
          const current = selected === node.key;
          const active = focusKey === node.key;
          return <div key={node.key} role="treeitem" aria-label={node.label} aria-level={depth}
            aria-posinset={pos} aria-setsize={size} aria-selected={current} aria-expanded={expanded}
            aria-description={node.count == null ? undefined : countText?.(node.count) ?? String(node.count)}
            tabIndex={active ? 0 : -1} ref={el => { if (el) refs.current.set(node.key, el); else refs.current.delete(node.key); }}
            className={[s.row, actions.length && s.actions, menuKey === node.key && s.menuOpen].filter(Boolean).join(" ")}
            title={node.title ?? node.label}
            onFocus={() => setFocused(node.key)} onKeyDown={e => keys(e, i)}
            onClick={event => {
              if (!event.currentTarget.contains(event.target as Node)) return;
              focus(node.key);
              onSelect(node.key);
            }}>
            <div className={s.indent} style={{ width: "calc(var(--hi-space-20) * " + (depth - 1) + ")" }} />
            <span className={s.arrow} aria-hidden="true"
              onClick={expanded === undefined ? undefined : event => {
                event.stopPropagation();
                focus(node.key);
                toggle(node.key);
              }}>
              {i === 0 && busy ? <Spin size="small" /> : expanded === undefined ? null :
                expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
            </span>
            <span className={s.label}>{node.label}</span>
            {node.count !== undefined && <span className={s.count}>{node.count}</span>}
            {!!actions.length && (
              <TreeActionMenu
                items={actions}
                label={msg.common.moreOf(node.label)}
                tabIndex={active ? 0 : -1}
                onOpen={(open) => setMenuKey((prev) => (open ? node.key : prev === node.key ? undefined : prev))}
              />
            )}
          </div>;
        })}
      </div>
      {!hidden && noResults && <p className={side.empty} role="status">{noMatch}</p>}
    </div>
    {create && <div className={side.foot}>
      <Button block icon={<Plus size={16} aria-hidden />} onClick={create.onClick}>{create.label}</Button>
    </div>}
  </div>;
}
