// 侧栏（DESIGN.md 3.3）：从导航清单生成；可见性、显示名称和顺序来自 /me/navigation（菜单管理只改顺序、启用、显示名称）。
import { useEffect, useMemo, useState } from "react";
import { Link, useLocation } from "react-router";
import { Popover } from "antd";
import { ChevronRight } from "lucide-react";
import { msg } from "@/i18n";
import type { NavNode } from "@/lib/auth";
import { findNav, navHref, NAV, type NavGroup, type NavLeaf } from "../nav";
import s from "./shell.module.css";

export interface SidebarProps {
  env: string | undefined;
  collapsed: boolean;
  navItems: NavNode[] | undefined;
  permissions: Set<string>;
  approvalsCount?: number;
  onNavigate?: () => void;
}

interface VisibleGroup {
  group: NavGroup;
  label: string;
  order: number;
  children: { item: NavLeaf; label: string; order: number }[];
}

function flatten(nodes: NavNode[] | undefined): Map<string, NavNode> {
  const map = new Map<string, NavNode>();
  const walk = (list: NavNode[] | undefined) => {
    for (const n of list ?? []) {
      map.set(n.key, n);
      walk(n.children);
    }
  };
  walk(nodes);
  return map;
}

/** 计算可见的菜单。服务端没有的键（新菜单、旧服务端）按权限项兜底。 */
export function visibleNav(navItems: NavNode[] | undefined, permissions: Set<string>, knownKeys: Set<string>): VisibleGroup[] {
  const nodes = flatten(navItems);
  const allowed = (perms: string[] | undefined) => !perms || perms.length === 0 || perms.some((p) => permissions.has(p));
  const out: VisibleGroup[] = [];
  NAV.forEach((g, gi) => {
    const gNode = nodes.get(g.backendKey);
    if (g.children) {
      const children = g.children
        .map((c, ci) => {
          const n = nodes.get(c.backendKey);
          const visible = n ? true : !knownKeys.has(c.backendKey) && allowed(c.perms);
          return visible ? { item: c, label: n?.name || c.label, order: n?.showOrder ?? (ci + 1) * 10 } : null;
        })
        .filter((x): x is { item: NavLeaf; label: string; order: number } => x !== null)
        .sort((a, b) => a.order - b.order);
      if (children.length) out.push({ group: g, label: gNode?.name || g.label, order: gNode?.showOrder ?? (gi + 1) * 10, children });
    } else {
      const visible = gNode ? true : !knownKeys.has(g.backendKey) && (g.key === "home" ? permissions.size > 0 : allowed(g.perms));
      if (visible) out.push({ group: g, label: gNode?.name || g.label, order: gNode?.showOrder ?? (gi + 1) * 10, children: [] });
    }
  });
  return out.sort((a, b) => a.order - b.order);
}

export function Sidebar({ env, collapsed, navItems, permissions, approvalsCount = 0, onNavigate }: SidebarProps) {
  const { pathname } = useLocation();
  const current = findNav(pathname);
  const knownKeys = useMemo(() => new Set(flatten(navItems).keys()), [navItems]);
  const groups = useMemo(() => visibleNav(navItems, permissions, knownKeys), [navItems, permissions, knownKeys]);
  const [open, setOpen] = useState<string | null>(current?.group.key ?? null);

  // 进入页面时自动展开它所在的分组（手风琴：同一时间只展开一个）
  useEffect(() => {
    if (current?.group.children) setOpen(current.group.key);
  }, [current?.group.key, current?.group.children]);

  const envGroups = groups.filter((g) => g.group.scope === "env");
  const platformGroups = groups.filter((g) => g.group.scope === "platform");

  const renderLeafLink = (g: VisibleGroup, c: VisibleGroup["children"][number], inFlyout = false) => {
    const isActive = current?.item?.key === c.item.key;
    return (
      <Link
        key={c.item.key}
        to={navHref(g.group, c.item, env)}
        className={inFlyout ? [s.flyoutItem, isActive ? s.active : ""].join(" ") : [s.navItem, isActive ? s.active : ""].join(" ")}
        aria-current={isActive ? "page" : undefined}
        onClick={onNavigate}
      >
        {inFlyout ? c.label : <span className={s.navLabel}>{c.label}</span>}
      </Link>
    );
  };

  const renderGroup = (g: VisibleGroup) => {
    const Icon = g.group.icon;
    const isCurrentGroup = current?.group.key === g.group.key;
    if (!g.group.children) {
      const isActive = isCurrentGroup;
      const count = g.group.key === "approvals" && approvalsCount > 0 ? approvalsCount : 0;
      const link = (
        <Link
          key={g.group.key}
          to={navHref(g.group, null, env)}
          className={[s.navItem, isActive ? s.active : ""].join(" ")}
          aria-current={isActive ? "page" : undefined}
          aria-label={count ? msg.shell.header.approvalsCount(count) : undefined}
          onClick={onNavigate}
        >
          <Icon aria-hidden />
          <span className={s.navLabel}>{g.label}</span>
          {count > 0 && <span className={s.count} aria-hidden>{count > 99 ? "99+" : count}</span>}
        </Link>
      );
      return collapsed ? (
        <Popover key={g.group.key} placement="right" content={<div className={s.flyoutTitle}>{g.label}</div>} arrow={false}>
          {link}
        </Popover>
      ) : (
        link
      );
    }
    const isOpen = open === g.group.key;
    const button = (
      <button
        type="button"
        className={s.navItem}
        aria-expanded={collapsed ? undefined : isOpen}
        onClick={() => setOpen(isOpen ? null : g.group.key)}
      >
        <Icon aria-hidden className={collapsed && isCurrentGroup ? undefined : undefined} />
        <span className={s.navLabel}>{g.label}</span>
        <ChevronRight aria-hidden className={s.chev} />
      </button>
    );
    if (collapsed) {
      return (
        <Popover
          key={g.group.key}
          placement="rightTop"
          arrow={false}
          trigger={["hover", "focus"]}
          content={
            <div className={s.flyout} role="menu" aria-label={g.label}>
              <div className={s.flyoutTitle}>{g.label}</div>
              {g.children.map((c) => renderLeafLink(g, c, true))}
            </div>
          }
        >
          <div className={[isCurrentGroup ? s.groupCurrent : ""].join(" ")}>
            <button type="button" className={[s.navItem, isCurrentGroup ? s.active : ""].join(" ")} aria-label={g.label}>
              <Icon aria-hidden />
            </button>
          </div>
        </Popover>
      );
    }
    return (
      <div key={g.group.key} className={[isOpen ? s.groupOpen : "", isCurrentGroup ? s.groupCurrent : ""].join(" ")}>
        {button}
        {isOpen && <div className={s.sub}>{g.children.map((c) => renderLeafLink(g, c))}</div>}
      </div>
    );
  };

  return (
    <nav className={s.sidebar} aria-label={msg.shell.header.mainNav}>
      <div className={s.navList}>
        {envGroups.map(renderGroup)}
        {platformGroups.length > 0 && envGroups.length > 0 && <div className={s.divider} role="separator" />}
        {platformGroups.map(renderGroup)}
      </div>
    </nav>
  );
}
