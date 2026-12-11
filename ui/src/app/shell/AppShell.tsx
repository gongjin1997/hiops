// 外壳（DESIGN.md 3.1–3.4）：页头、侧栏、内容区。所有页面共用同一个页头和同一列侧栏；页面不写外壳相关的样式。
import { Suspense, useEffect, useMemo, useState } from "react";
import { Navigate, Outlet, useLocation, useNavigate, useNavigation as useRouterNavigation } from "react-router";
import { Button, Drawer } from "antd";
import { useQuery } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { PageState } from "@/components/States/States";
import { loginUrl, useMe, useNavigation } from "@/lib/auth";
import { normalizeEnvClass, useEnvId, useEnvironments } from "@/lib/env";
import { readPref, writePref } from "@/lib/prefs";
import { api, enc, setUnauthenticatedHandler } from "@/lib/request/client";
import { allPages, findNav, navHref } from "../nav";
import { Header } from "./Header";
import { PageMetaProvider, usePageMeta, type Crumb } from "@/lib/page/meta";
import { recordVisit, SearchPalette } from "./SearchPalette";
import { Sidebar, visibleNav } from "./Sidebar";
import s from "./shell.module.css";

export type ShellScope = "env" | "platform";

const useMedia = (query: string) => {
  const [match, setMatch] = useState(() => typeof window !== "undefined" && window.matchMedia(query).matches);
  useEffect(() => {
    const mq = window.matchMedia(query);
    const on = () => setMatch(mq.matches);
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, [query]);
  return match;
};

export function AppShell({ scope }: { scope: ShellScope }) {
  return (
    <PageMetaProvider>
      <ShellInner scope={scope} />
    </PageMetaProvider>
  );
}

function ShellInner({ scope }: { scope: ShellScope }) {
  const env = useEnvId();
  const location = useLocation();
  const navigate = useNavigate();
  const routerNav = useRouterNavigation();
  const me = useMe();
  const envs = useEnvironments();
  const platform = scope === "platform";
  const navEnv = env ?? envs.data?.[0]?.id;
  const navigation = useNavigation(navEnv);
  const { extra } = usePageMeta();

  // 会话失效：跳到登录页并带返回地址（9.4 错误模型）
  useEffect(() => {
    setUnauthenticatedHandler(() => {
      const here = location.pathname + location.search;
      navigate(loginUrl(here), { replace: true });
    });
    return () => setUnauthenticatedHandler(null);
  }, [location.pathname, location.search, navigate]);

  // 侧栏折叠：宽屏记在本地偏好；992–1199 默认折叠；更窄收进抽屉
  const narrow = useMedia("(max-width: 991px)");
  const medium = useMedia("(max-width: 1199px)");
  const [collapsedPref, setCollapsedPref] = useState(() => readPref("sidebarCollapsed", false));
  const [drawerOpen, setDrawerOpen] = useState(false);
  const collapsed = !narrow && (medium ? true : collapsedPref);
  const toggleNav = () => {
    if (narrow) setDrawerOpen(true);
    else {
      setCollapsedPref((v) => {
        writePref("sidebarCollapsed", !v);
        return !v;
      });
    }
  };

  // Ctrl / ⌘ + K 打开搜索面板
  const [searchOpen, setSearchOpen] = useState(false);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setSearchOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const permissions = useMemo(() => new Set(navigation.data?.permissions ?? []), [navigation.data]);
  const approvals = useQuery({
    queryKey: [navEnv ?? "", "approvals", "summary"],
    queryFn: () => api.get<{ pendingForMe: number }>(`/environments/${enc(navEnv ?? "")}/approvals/summary`),
    enabled: !!navEnv && (permissions.has("approval.request:decide") || permissions.has("approval.request:create")),
    refetchInterval: 60_000,
  });

  // 面包屑：分组 / 页面 / 对象 / 子页
  const current = findNav(location.pathname);
  const crumbs: Crumb[] = useMemo(() => {
    const out: Crumb[] = [];
    if (location.pathname.startsWith("/account")) {
      out.push({ label: msg.shell.nav.account, to: "/account/profile" });
    } else if (location.pathname.startsWith("/console/components")) {
      out.push({ label: msg.shell.nav.components });
    } else if (current) {
      if (current.item) {
        out.push({ label: current.group.label });
        out.push({ label: current.item.label, to: navHref(current.group, current.item, env) });
      } else {
        out.push({ label: current.group.label, to: navHref(current.group, null, env) });
      }
    }
    for (const c of extra) out.push(c);
    return out;
  }, [location.pathname, current, extra, env]);

  // 文档标题：“当前项 · 上一级 · 运维平台”
  useEffect(() => {
    const parts = crumbs.slice(-2).reverse().map((c) => c.label);
    document.title = [...parts, msg.common.product].join(msg.common.titleSep);
  }, [crumbs]);

  // 最近访问（搜索面板用）
  useEffect(() => {
    const last = crumbs[crumbs.length - 1];
    if (last && (location.pathname.startsWith("/console") || location.pathname.startsWith("/account"))) {
      // 对象页记“对象 · 页面”，普通页面只记页面名
      const label = extra.length > 0 && crumbs.length >= 2 ? `${last.label}${msg.common.titleSep}${crumbs[crumbs.length - 2]?.label ?? ""}` : last.label;
      recordVisit({ path: location.pathname + location.search, label });
    }
  }, [crumbs, extra.length, location.pathname, location.search]);

  // 须改密（临时密码或密码过期）：前端只放行改密页（7.9）
  if (me.data && (me.data.security?.mustChangePassword || me.data.security?.passwordExpired)) {
    return <Navigate to="/login" replace />;
  }

  const currentEnv = envs.data?.find((e) => e.id === env);
  const production = !platform && normalizeEnvClass(currentEnv?.class) === "production";
  const homeEnv = env ?? envs.data?.[0]?.id;
  const homeHref = homeEnv ? `/console/env/${enc(homeEnv)}/home` : "/console";

  const visible = visibleNav(navigation.data?.items, permissions, new Set());
  const searchable = allPages().filter((p) =>
    visible.some((g) => g.group.key === p.group.key && (p.item ? g.children.some((c) => c.item.key === p.item?.key) : true)),
  );

  // 地址里的环境不可访问：内容区显示整页状态，并提供环境面板（2.9 第 8 条）
  const envGone = !platform && !!env && envs.isSuccess && !currentEnv;

  const sidebar = (
    <Sidebar
      env={navEnv}
      collapsed={collapsed}
      navItems={navigation.data?.items}
      permissions={permissions}
      approvalsCount={approvals.data?.pendingForMe ?? 0}
      onNavigate={() => setDrawerOpen(false)}
    />
  );

  return (
    <div className={collapsed ? s.collapsed : undefined}>
      <Header
        crumbs={crumbs}
        homeHref={homeHref}
        env={env}
        platform={platform}
        production={production}
        user={me.data?.user}
        canManageEnvs={permissions.has("system.environment:read")}
        onToggleNav={toggleNav}
        onOpenSearch={() => setSearchOpen(true)}
        narrow={narrow}
      />
      {routerNav.state === "loading" && <div className={s.progress} role="progressbar" aria-label={msg.common.loading} />}
      {narrow ? (
        <Drawer open={drawerOpen} placement="left" size={260} onClose={() => setDrawerOpen(false)} closable={false}
          styles={{ body: { padding: 8 }, section: { background: "var(--hi-color-bg-layout)" } }}>
          <div className={s.drawerNav}>{sidebar}</div>
        </Drawer>
      ) : (
        sidebar
      )}
      <main className={s.main} id="hi-main">
        {envGone ? (
          <PageState
            kind="envGone"
            actions={<Button onClick={() => navigate(homeHref)}>{msg.shell.states.switchEnv}</Button>}
          />
        ) : (
          <Suspense fallback={<div className={s.progress} role="progressbar" aria-label={msg.common.loading} />}>
            <Outlet />
          </Suspense>
        )}
      </main>
      <SearchPalette open={searchOpen} onClose={() => setSearchOpen(false)} pages={searchable} env={navEnv} />
    </div>
  );
}
