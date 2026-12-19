// 侧栏（DESIGN.md 3.3、8.8）：从导航清单生成；可见性、显示名称和顺序来自 /me/navigation（菜单管理只改顺序、启用、显示名称）。
import { useCallback, useEffect, useId, useMemo, useRef, useState, type FocusEvent, type KeyboardEvent } from "react";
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

const MAIN_FOCUSABLE =
  '#hi-main a[href], #hi-main button:not([disabled]), #hi-main input:not([disabled]), #hi-main select:not([disabled]), #hi-main textarea:not([disabled]), #hi-main [tabindex]:not([tabindex="-1"])';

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

interface CollapsedGroupProps {
  group: VisibleGroup;
  env: string | undefined;
  isCurrentGroup: boolean;
  activeItemKey: string | undefined;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onNavigate?: () => void;
  onMoveFocus: (from: HTMLElement, delta: 1 | -1) => boolean;
}

/** 折叠态的一级图标分组：悬停、聚焦或键盘打开浮层，支持 Tab/方向键进入子链、Esc/← 回焦且无焦点陷阱。 */
function CollapsedGroup({
  group: g, env, isCurrentGroup, activeItemKey, open, onOpenChange, onNavigate, onMoveFocus,
}: CollapsedGroupProps) {
  const Icon = g.group.icon;
  const flyoutId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const flyoutRef = useRef<HTMLDivElement>(null);
  const suppressFocusOpen = useRef(false);
  const pendingFocus = useRef<"first" | "last" | null>(null);

  const flyoutLinks = useCallback(
    () => [...(flyoutRef.current?.querySelectorAll<HTMLAnchorElement>("a") ?? [])],
    [],
  );

  const focusFlyoutEdge = useCallback(
    (edge: "first" | "last"): boolean => {
      const links = flyoutLinks();
      const target = edge === "first" ? links[0] : links[links.length - 1];
      if (!target) return false;
      target.focus();
      return document.activeElement === target;
    },
    [flyoutLinks],
  );

  useEffect(() => {
    if (!open || !pendingFocus.current) return;
    if (focusFlyoutEdge(pendingFocus.current)) {
      pendingFocus.current = null;
      return;
    }
    let timer: number | undefined;
    const raf = window.requestAnimationFrame(() => {
      if (pendingFocus.current && focusFlyoutEdge(pendingFocus.current)) {
        pendingFocus.current = null;
        return;
      }
      timer = window.setTimeout(() => {
        if (pendingFocus.current && focusFlyoutEdge(pendingFocus.current)) {
          pendingFocus.current = null;
        }
      }, 30);
    });
    return () => {
      window.cancelAnimationFrame(raf);
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [open, focusFlyoutEdge]);

  const closeToTrigger = () => {
    suppressFocusOpen.current = true;
    pendingFocus.current = null;
    onOpenChange(false);
    triggerRef.current?.focus();
  };

  const handleBoundaryBlur = (e: FocusEvent) => {
    const next = e.relatedTarget as Node | null;
    if (next && (flyoutRef.current?.contains(next) || triggerRef.current?.contains(next))) return;
    suppressFocusOpen.current = false;
    pendingFocus.current = null;
    onOpenChange(false);
  };

  const onTriggerKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === "Tab" && !e.shiftKey) {
      if (!open) return;
      e.preventDefault();
      if (!focusFlyoutEdge("first")) pendingFocus.current = "first";
      return;
    }
    if (e.key === "Tab" && e.shiftKey) {
      pendingFocus.current = null;
      onOpenChange(false);
      return;
    }
    if (e.key === "Enter" || e.key === " " || e.key === "ArrowRight" || e.key === "ArrowDown") {
      e.preventDefault();
      if (open && focusFlyoutEdge("first")) return;
      pendingFocus.current = "first";
      onOpenChange(true);
      return;
    }
    if (e.key === "Escape" && open) {
      e.preventDefault();
      e.stopPropagation();
      pendingFocus.current = null;
      onOpenChange(false);
    }
  };

  const onItemKeyDown = (idx: number, e: KeyboardEvent<HTMLAnchorElement>) => {
    const links = flyoutLinks();
    if (!links.length) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      links[(idx + 1) % links.length]?.focus();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      links[(idx - 1 + links.length) % links.length]?.focus();
    } else if (e.key === "Home") {
      e.preventDefault();
      links[0]?.focus();
    } else if (e.key === "End") {
      e.preventDefault();
      links[links.length - 1]?.focus();
    } else if (e.key === "Escape" || e.key === "ArrowLeft") {
      e.preventDefault();
      e.stopPropagation();
      closeToTrigger();
    } else if (e.key === "Tab" && !e.shiftKey) {
      if (idx < links.length - 1) {
        e.preventDefault();
        links[idx + 1]?.focus();
      } else {
        pendingFocus.current = null;
        onOpenChange(false);
        if (triggerRef.current && onMoveFocus(triggerRef.current, 1)) {
          e.preventDefault();
        }
      }
    } else if (e.key === "Tab" && e.shiftKey) {
      if (idx > 0) {
        e.preventDefault();
        links[idx - 1]?.focus();
      } else {
        e.preventDefault();
        closeToTrigger();
      }
    }
  };

  return (
    <Popover
      open={open}
      placement="rightTop"
      arrow={false}
      trigger={["hover"]}
      onOpenChange={(next) => {
        if (!next) {
          const active = document.activeElement;
          if (active && flyoutRef.current?.contains(active)) return;
          pendingFocus.current = null;
        }
        onOpenChange(next);
      }}
      afterOpenChange={(visible) => {
        if (visible && pendingFocus.current && focusFlyoutEdge(pendingFocus.current)) {
          pendingFocus.current = null;
        }
      }}
      content={
        <div
          ref={flyoutRef}
          id={flyoutId}
          className={s.flyout}
          role="menu"
          aria-label={g.label}
          tabIndex={-1}
          onBlur={handleBoundaryBlur}
        >
          <div className={s.flyoutTitle}>{g.label}</div>
          {g.children.map((c, idx) => {
            const isActive = activeItemKey === c.item.key;
            return (
              <Link
                key={c.item.key}
                to={navHref(g.group, c.item, env)}
                className={[s.flyoutItem, isActive ? s.active : ""].join(" ")}
                aria-current={isActive ? "page" : undefined}
                onKeyDown={(e) => onItemKeyDown(idx, e)}
                onClick={() => {
                  pendingFocus.current = null;
                  onOpenChange(false);
                  onNavigate?.();
                }}
              >
                {c.label}
              </Link>
            );
          })}
        </div>
      }
    >
      <div className={[isCurrentGroup ? s.groupCurrent : ""].join(" ")}>
        <button
          ref={triggerRef}
          type="button"
          data-sidebar-item=""
          className={[s.navItem, isCurrentGroup ? s.active : ""].join(" ")}
          aria-label={g.label}
          aria-haspopup="menu"
          aria-expanded={open}
          aria-controls={open ? flyoutId : undefined}
          onFocus={() => {
            if (suppressFocusOpen.current) {
              suppressFocusOpen.current = false;
              return;
            }
            onOpenChange(true);
          }}
          onBlur={handleBoundaryBlur}
          onKeyDown={onTriggerKeyDown}
          onClick={() => {
            suppressFocusOpen.current = false;
            if (!open) onOpenChange(true);
          }}
        >
          <Icon aria-hidden />
        </button>
      </div>
    </Popover>
  );
}

export function Sidebar({ env, collapsed, navItems, permissions, onNavigate }: SidebarProps) {
  const { pathname } = useLocation();
  const current = findNav(pathname);
  const groups = useMemo(() => visibleNav(navItems, permissions), [navItems, permissions]);
  const [open, setOpen] = useState<string | null>(current?.group.key ?? null);
  const [openFlyout, setOpenFlyout] = useState<string | null>(null);
  const navRef = useRef<HTMLElement>(null);

  // 进入页面时自动展开它所在的分组（手风琴：同一时间只展开一个）；路由或折叠态变化时收起旧浮层
  useEffect(() => {
    if (current?.group.children) setOpen(current.group.key);
    setOpenFlyout(null);
  }, [current?.group.key, current?.group.children, pathname, collapsed]);

  const moveSidebarFocus = useCallback((from: HTMLElement, delta: 1 | -1): boolean => {
    const items = [...(navRef.current?.querySelectorAll<HTMLElement>("[data-sidebar-item]") ?? [])];
    const idx = items.indexOf(from);
    if (idx < 0) return false;
    const next = items[idx + delta];
    if (next) {
      next.focus();
      return true;
    }
    if (delta === 1) {
      for (const mainTarget of document.querySelectorAll<HTMLElement>(MAIN_FOCUSABLE)) {
        if (mainTarget.closest('[hidden], [aria-hidden="true"]')) continue;
        const style = window.getComputedStyle(mainTarget);
        if (style.display === "none" || style.visibility === "hidden") continue;
        mainTarget.focus();
        if (document.activeElement === mainTarget) return true;
      }
    }
    return false;
  }, []);

  const envGroups = groups.filter((g) => g.group.scope === "env");
  const platformGroups = groups.filter((g) => g.group.scope === "platform");

  const renderLeafLink = (g: VisibleGroup, c: VisibleGroup["children"][number]) => {
    const isActive = current?.item?.key === c.item.key;
    return (
      <Link
        key={c.item.key}
        to={navHref(g.group, c.item, env)}
        className={[s.navItem, isActive ? s.active : ""].join(" ")}
        aria-current={isActive ? "page" : undefined}
        onClick={onNavigate}
      >
        <span className={s.navLabel}>{c.label}</span>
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
          data-sidebar-item=""
          className={[s.navItem, isActive ? s.active : ""].join(" ")}
          aria-label={collapsed ? g.label : undefined}
          aria-current={isActive ? "page" : undefined}
          onFocus={() => setOpenFlyout(null)}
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
    if (collapsed) {
      return (
        <CollapsedGroup
          key={g.group.key}
          group={g}
          env={env}
          isCurrentGroup={isCurrentGroup}
          activeItemKey={current?.item?.key}
          open={openFlyout === g.group.key}
          onOpenChange={(next) => setOpenFlyout((prev) => (next ? g.group.key : prev === g.group.key ? null : prev))}
          onNavigate={onNavigate}
          onMoveFocus={moveSidebarFocus}
        />
      );
    }
    const isOpen = open === g.group.key;
    const button = (
      <button
        type="button"
        data-sidebar-item=""
        className={s.navItem}
        aria-expanded={isOpen}
        onClick={() => setOpen(isOpen ? null : g.group.key)}
      >
        <Icon aria-hidden />
        <span className={s.navLabel}>{g.label}</span>
        <ChevronRight aria-hidden className={s.chev} />
      </button>
    );
    return (
      <div key={g.group.key} className={[isOpen ? s.groupOpen : "", isCurrentGroup ? s.groupCurrent : ""].join(" ")}>
        {button}
        {isOpen && <div className={s.sub}>{g.children.map((c) => renderLeafLink(g, c))}</div>}
      </div>
    );
  };

  return (
    <nav ref={navRef} className={s.sidebar} aria-label={msg.shell.header.mainNav}>
      <div className={s.navList}>
        {envGroups.map(renderGroup)}
        {platformGroups.length > 0 && envGroups.length > 0 && <div className={s.divider} role="separator" />}
        {platformGroups.map(renderGroup)}
      </div>
    </nav>
  );
}
