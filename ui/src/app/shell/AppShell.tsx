// 外壳（DESIGN.md 3.1–3.4）：页头、侧栏、内容区。所有页面共用同一个页头和同一列侧栏；页面不写外壳相关的样式。
import { Suspense, useEffect, useMemo, useState } from "react";
import { Navigate, Outlet, useMatch, useLocation, useNavigate, useNavigation as useRouterNavigation } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Button, Drawer } from "antd";
import { msg } from "@/i18n";
import { PageState } from "@/components/States/States";
import { authKeys, loginUrl, useMe, type Navigation } from "@/lib/auth";
import { normalizeEnvClass, useEnvId, useEnvironments } from "@/lib/env";
import { readPref, writePref } from "@/lib/prefs";
import { api, enc, setUnauthenticatedHandler } from "@/lib/request/client";
import { allPages, findNav, navHref } from "../nav";
import { FilesTarget, MemberTarget } from "./EnvSwitcher";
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

const memberPath = "/console/admin/environments/:id/members";

export function AppShell({ scope }: { scope: ShellScope }) {
  const me = useMe();
  const memberEnv = useMatch(memberPath)?.params.id;
  const user = me.data?.user;
  const context = JSON.stringify([user?.subjectType, user?.id, user?.isAdmin, memberEnv]);
  return (
    <PageMetaProvider key={context}>
      <ShellInner scope={scope} memberEnv={memberEnv} />
    </PageMetaProvider>
  );
}

function ShellInner({ scope, memberEnv }: { scope: ShellScope; memberEnv?: string }) {
  const env = useEnvId();
  const location = useLocation();
  const navigate = useNavigate();
  const routerNav = useRouterNavigation();
  const me = useMe();
  const envs = useEnvironments();
  const platform = scope === "platform";
  const navEnv = memberEnv ?? env ?? envs.data?.[0]?.id;
  // 进入或切回环境时重新核对权限。读取完成前，侧栏、搜索和内容区都不能沿用旧授权。
  const navigation = useQuery({
    queryKey: authKeys.navigation(navEnv ?? ""),
    enabled: !!me.data?.user.id && !me.error && envs.isSuccess,
    queryFn: ({ signal }) => api.get<Navigation>("/me/navigation", {
      query: { environment: navEnv ?? "" }, signal, expectedStatus: 200,
      headers: { "Cache-Control": "no-store" }, get skipAuthRedirect() { return signal.aborted; },
    }),
    staleTime: 0, refetchOnMount: "always", retry: false,
  });
  const data = navigation.data;
  const ready = !me.error && !!me.data?.user.id && envs.isSuccess && navigation.isSuccess &&
    navigation.fetchStatus === "idle" && data?.environmentId === (navEnv ?? "") &&
    Array.isArray(data.items) && Array.isArray(data.permissions);
  const granted = ready && (!env || envs.data?.some(e => e.id === env)) ? data : undefined;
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

  const permissions = useMemo(() => new Set(granted?.permissions ?? []), [granted]);

  // 面包屑：分组 / 页面 / 对象 / 子页
  const current = useMemo(() => findNav(location.pathname), [location.pathname]);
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
    if (granted) for (const c of extra) out.push(c);
    return out;
  }, [location.pathname, current, extra, env, granted]);

  // 文档标题：“当前项 · 上一级 · 运维平台”
  useEffect(() => {
    const parts = crumbs.slice(-2).reverse().map((c) => c.label);
    document.title = [...parts, msg.common.product].join(msg.common.titleSep);
  }, [crumbs]);

  const owner = JSON.stringify([me.data?.user.subjectType, me.data?.user.id]);
  const visible = useMemo(() => visibleNav(granted?.items, permissions), [granted, permissions]);
  const canRecord = visible.some(g => g.group.key === current?.group.key &&
    (!current.item || g.children.some(c => c.item.key === current.item?.key)));
  // 最近访问（搜索面板用）
  useEffect(() => {
    const last = crumbs[crumbs.length - 1];
    if (canRecord && last) {
      // 对象页记“对象 · 页面”，普通页面只记页面名
      const label = extra.length > 0 && crumbs.length >= 2 ? `${last.label}${msg.common.titleSep}${crumbs[crumbs.length - 2]?.label ?? ""}` : last.label;
      recordVisit({ owner, env: navEnv ?? "", path: location.pathname + location.search, label });
    }
  }, [crumbs, extra.length, location.pathname, location.search, canRecord, owner, navEnv]);

  // 须改密（临时密码或密码过期）：前端只放行改密页（7.9）
  if (me.data && (me.data.security?.mustChangePassword || me.data.security?.passwordExpired)) {
    return <Navigate to="/login" replace />;
  }

  const currentEnv = envs.data?.find((e) => e.id === env);
  const production = !platform && normalizeEnvClass(currentEnv?.class) === "production";
  const homeEnv = env ?? envs.data?.[0]?.id;
  const homeHref = homeEnv ? `/console/env/${enc(homeEnv)}/home` : "/console";

  const searchable = allPages().flatMap(p => {
    const group = visible.find(g => g.group.key === p.group.key);
    const item = group?.children.find(c => c.item.key === p.item?.key);
    if (!group || (p.item && !item)) return [];
    return [{ ...p, group: { ...p.group, label: group.label }, label: item?.label ?? group.label }];
  });

  // 地址里的环境不可访问：内容区显示整页状态，并提供环境面板（2.9 第 8 条）
  const envGone = !platform && !!env && envs.isSuccess && !currentEnv;

  const sidebar = (
    <Sidebar
      env={navEnv}
      collapsed={collapsed}
      navItems={granted?.items}
      permissions={permissions}
      onNavigate={() => setDrawerOpen(false)}
    />
  );

  return (
    <div className={collapsed ? s.collapsed : undefined}>
      <MemberTarget.Provider value={currentEnv && !permissions.has("system.environment:read") && granted?.envPermissions?.includes("env.member:write") && permissions.has("env.member:write") ? env : undefined}>
        <FilesTarget.Provider value={currentEnv && granted?.envPermissions?.includes("env.settings:write") &&
          permissions.has("env.settings:write") ? env : undefined}>
          <Header
            crumbs={crumbs}
            homeHref={homeHref}
            env={env}
            platform={platform}
            production={production}
            user={me.data?.user}
            canManageEnvs={searchable.some(p => p.key === "admin.environments")}
            onToggleNav={toggleNav}
            onOpenSearch={() => setSearchOpen(true)}
            narrow={narrow}
          />
        </FilesTarget.Provider>
      </MemberTarget.Provider>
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
        ) : envs.isLoading || navigation.isFetching ? (
          <div className={s.progress} role="progressbar" aria-label={msg.common.loading} />
        ) : !ready ? (
          <PageState kind="error" actions={<Button onClick={() => void (me.error ? me : envs.error ? envs : navigation).refetch()}>{msg.common.retry}</Button>} />
        ) : (
          <Suspense fallback={<div className={s.progress} role="progressbar" aria-label={msg.common.loading} />}>
            <Outlet />
          </Suspense>
        )}
      </main>
      {ready && !envGone && <SearchPalette key={navEnv} owner={owner} open={searchOpen} onClose={() => setSearchOpen(false)} pages={searchable} env={navEnv} />}
    </div>
  );
}
