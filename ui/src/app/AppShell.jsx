// 统一外壳（DESIGN.md 3.1–3.5：48px 固定页头、单 h1 面包屑、220/56px 手风琴权限侧栏、生产 2px 红线、零页面级滚动）。
import React, { useEffect, useMemo, useState } from "react";
import { Icon, IconButton, EmptyState, Button, PageCard } from "../components";
import { useAuth, isPlatformPath } from "../lib/auth";
import { Link, useRouter } from "../lib/router";
import { findIconByKey, matchNavLeaf, NAV_GROUPS } from "../lib/nav-manifest";
import { brand, commonCopy } from "../i18n/zh-CN";
import { EnvSwitcher, HelpAndAccountMenus, SearchPalette } from "./HeaderMenus";

const SIDEBAR_PREF_KEY = "hiops.ui.sidebar.collapsed";

export function BrandLogo() {
  return (
    <svg viewBox="0 0 40 26" aria-hidden="true">
      <path
        fill="var(--hi-color-primary)"
        transform="translate(1 1)"
        d="M28.752,24V0h8.239A1.015,1.015,0,0,1,38,1.021V22.979A1.015,1.015,0,0,1,36.991,24ZM11.939,24V14.127a.676.676,0,0,1,.672-.68H25.389a.677.677,0,0,1,.673.68V24ZM1.009,24A1.015,1.015,0,0,1,0,22.979V1.021A1.015,1.015,0,0,1,1.009,0H9.248V24Zm11.6-13.447a.677.677,0,0,1-.672-.681V0H26.062V9.872a.677.677,0,0,1-.673.681Z"
      />
    </svg>
  );
}

export function AppShell({ crumbs, children }) {
  const { pathname, navigate, recordRecent } = useRouter();
  const { activeEnv, activeEnvId, envInaccessible, navigation, pendingApprovals, environments, switchEnvironment } = useAuth();
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return window.localStorage.getItem(SIDEBAR_PREF_KEY) === "1";
    } catch {
      return false;
    }
  });
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);

  const matchedLeaf = useMemo(() => matchNavLeaf(pathname), [pathname]);
  const [openGroup, setOpenGroup] = useState(() => matchedLeaf?.groupKey || "");

  useEffect(() => {
    if (matchedLeaf?.groupKey) {
      setOpenGroup(matchedLeaf.groupKey);
    }
    setDrawerOpen(false);
  }, [pathname, matchedLeaf?.groupKey]);

  // Ctrl+K / ⌘+K 全局搜索快捷键
  useEffect(() => {
    const onKey = (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setSearchOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const computedCrumbs = useMemo(() => {
    if (crumbs && crumbs.length > 0) return crumbs;
    if (!matchedLeaf) return [{ label: brand.shortName }];
    const arr = [];
    if (matchedLeaf.groupName) arr.push({ label: matchedLeaf.groupName });
    arr.push({ label: matchedLeaf.name });
    return arr;
  }, [crumbs, matchedLeaf]);

  const crumbString = computedCrumbs.map((c) => c.label).filter(Boolean).join(" › ");
  const docTitle = useMemo(() => {
    const labels = computedCrumbs.map((c) => c.label).filter(Boolean);
    const reversed = [...labels].reverse();
    return reversed.length ? `${reversed.join(" · ")} · ${brand.shortName}` : brand.shortName;
  }, [crumbString]);

  // 同步文档标题与最近访问记录（DESIGN.md 3.2）
  useEffect(() => {
    document.title = docTitle;
    if (crumbString) {
      recordRecent({ path: pathname, title: crumbString });
    }
  }, [docTitle, crumbString, pathname, recordRecent]);

  function toggleSidebar() {
    if (window.innerWidth < 992) {
      setDrawerOpen((v) => !v);
      return;
    }
    setCollapsed((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem(SIDEBAR_PREF_KEY, next ? "1" : "0");
      } catch {
        // ignore storage errors
      }
      return next;
    });
  }

  const platform = isPlatformPath(pathname);
  const isProdHeader = !platform && activeEnv?.class === "production";
  const isMac = typeof navigator !== "undefined" && /Mac/i.test(navigator.platform || "");
  const homePath = `/console/env/${encodeURIComponent(activeEnvId || "main")}/home`;

  // 若服务端暂未返回菜单（刚登录的短暂瞬间），回退空数组等待；有返回则严格按服务端权限树渲染
  const navTree = navigation && navigation.length > 0 ? navigation : [];
  const envNavItems = navTree.filter((n) => n.scope !== "platform" && n.key !== "system");
  const sysNavItems = navTree.filter((n) => n.scope === "platform" || n.key === "system");

  function renderNavNode(node) {
    const iconName = findIconByKey(node.key);
    const hasChildren = Array.isArray(node.children) && node.children.length > 0;
    const isLeafActive = !hasChildren && (pathname === node.path || pathname.startsWith(`${node.path}/`));
    const isOpen = openGroup === node.key;

    if (!hasChildren) {
      const badge = node.key === "approvals" && pendingApprovals > 0
        ? (pendingApprovals > 99 ? "99+" : String(pendingApprovals))
        : "";
      return (
        <Link
          key={node.key}
          to={node.path}
          className={`nav-item ${isLeafActive ? "is-active" : ""}`}
          aria-current={isLeafActive ? "page" : undefined}
          title={collapsed ? node.name : undefined}
        >
          <Icon name={iconName} size={16} />
          <span>{node.name}</span>
          {badge ? (
            <span className="nav-count" aria-label={`${node.name}，${pendingApprovals} 项待处理`}>
              {badge}
            </span>
          ) : null}
        </Link>
      );
    }

    return (
      <div key={node.key} className={`nav-group ${isOpen ? "is-open" : ""}`}>
        <button
          type="button"
          className="nav-item"
          aria-expanded={isOpen}
          title={collapsed ? node.name : undefined}
          onClick={() => setOpenGroup((cur) => (cur === node.key ? "" : node.key))}
        >
          <Icon name={iconName} size={16} />
          <span>{node.name}</span>
          <Icon name="chev-right" size={14} className="chev" />
        </button>
        <div className="nav-sub">
          {node.children.map((child) => {
            const active = pathname === child.path || pathname.startsWith(`${child.path}/`) || matchedLeaf?.key === child.key;
            return (
              <Link
                key={child.key}
                to={child.path}
                className={`nav-item ${active ? "is-active" : ""}`}
                aria-current={active ? "page" : undefined}
              >
                <span>{child.name}</span>
              </Link>
            );
          })}
        </div>
      </div>
    );
  }

  return (
    <div className={`shell-root ${collapsed ? "is-collapsed" : ""} ${drawerOpen ? "is-drawer-open" : ""}`.trim()}>
      <header className={`shell-header ${isProdHeader ? "is-production" : ""}`.trim()}>
        <div className="shell-brand">
          <IconButton icon="menu" label={collapsed ? "展开导航" : "折叠导航"} onClick={toggleSidebar} />
          <Link to={homePath} className="shell-logo">
            <BrandLogo />
            <span>{brand.shortName}</span>
          </Link>
        </div>

        <nav className="shell-crumb" aria-label="当前位置">
          {computedCrumbs.map((c, idx) => {
            const last = idx === computedCrumbs.length - 1;
            return (
              <React.Fragment key={c.label || idx}>
                {idx > 0 ? <span className="sep" aria-hidden="true">/</span> : null}
                {last ? (
                  <h1 className="current" title={c.label}>{c.label}</h1>
                ) : c.to ? (
                  <Link to={c.to}>{c.label}</Link>
                ) : (
                  <span>{c.label}</span>
                )}
              </React.Fragment>
            );
          })}
        </nav>

        <button
          type="button"
          className="shell-search"
          aria-label="打开全局搜索"
          onClick={() => setSearchOpen(true)}
        >
          <Icon name="search" size={16} />
          <span>{commonCopy.search}</span>
          <kbd>{isMac ? "⌘ K" : "Ctrl K"}</kbd>
        </button>

        <EnvSwitcher currentCrumb={computedCrumbs.map((c) => c.label).join(" › ")} />
        <HelpAndAccountMenus />
      </header>

      {drawerOpen ? <div className="mask" onClick={() => setDrawerOpen(false)} /> : null}

      <nav className="shell-sidebar" aria-label="主导航">
        {envNavItems.map(renderNavNode)}
        {envNavItems.length > 0 && sysNavItems.length > 0 ? <div className="nav-divider" /> : null}
        {sysNavItems.map(renderNavNode)}
        {navTree.length === 0 ? (
          <div className="hint" style={{ padding: "12px" }}>
            {NAV_GROUPS.length > 0 ? "正在加载菜单…" : ""}
          </div>
        ) : null}
      </nav>

      <main className="shell-main">
        {envInaccessible ? (
          <PageCard>
            <EmptyState
              page
              icon="lock"
              title={commonCopy.envInaccessibleTitle}
              desc={commonCopy.envInaccessibleDesc}
              action={environments[0] ? (
                <Button variant="primary" onClick={() => switchEnvironment(environments[0].id)}>
                  切换到 {environments[0].name || environments[0].id}
                </Button>
              ) : (
                <Button onClick={() => navigate("/account/profile")}>查看个人账号</Button>
              )}
            />
          </PageCard>
        ) : children}
      </main>

      <SearchPalette open={searchOpen} onClose={() => setSearchOpen(false)} />
    </div>
  );
}
