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
  onNavigate?: () => void;
}

interface VisibleGroup {
  group: NavGroup;
  label: string;
  order: number;
  children: { item: NavLeaf; label: string; order: number }[];
}

/** 菜单须同时在当前导航和授权范围内。缺席的菜单可能已被停用。 */
export function visibleNav(navItems: NavNode[] | undefined, permissions: Set<string>): VisibleGroup[] {
  const nodes = new Map(navItems?.map(n => [n.key, n]));
  const allowed = (perms: string[] | undefined) => perms?.some(p => permissions.has(p));
  const out: VisibleGroup[] = [];
  NAV.forEach((g, gi) => {
    const root = nodes.get(g.backendKey);
    if (!root || root.scope !== (g.scope === "env" ? "environment" : "platform")) return;
    const children: VisibleGroup["children"] = [];
    if (g.children) {
      for (const item of g.children) {
        const n = root.children?.find(c => c.key === item.backendKey && c.scope === root.scope);
        if (n && allowed(item.perms)) children.push({ item, label: n.name || item.label, order: n.showOrder });
      }
      if (!children.length) return;
      children.sort((a, b) => a.order - b.order);
    } else if (g.key === "home" ? ![...permissions].some(p => !p.startsWith("system.") && p.endsWith(":read")) : !allowed(g.perms)) {
      return;
    }
    out.push({ group: g, label: root.name || g.label, order: root.showOrder ?? (gi + 1) * 10, children });
  });
  return out.sort((a, b) => a.order - b.order);
}

export function Sidebar({ env, collapsed, navItems, permissions, onNavigate }: SidebarProps) {
  const { pathname } = useLocation();
  const current = findNav(pathname);
  const groups = useMemo(() => visibleNav(navItems, permissions), [navItems, permissions]);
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
      const link = (
        <Link
          key={g.group.key}
          to={navHref(g.group, null, env)}
          className={[s.navItem, isActive ? s.active : ""].join(" ")}
          aria-current={isActive ? "page" : undefined}
          onClick={onNavigate}
        >
          <Icon aria-hidden />
          <span className={s.navLabel}>{g.label}</span>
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
        <Icon aria-hidden />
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
