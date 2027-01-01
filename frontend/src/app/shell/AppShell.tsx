// 外壳：左边是一整列侧栏（标志、导航、账号），右边是顶栏和内容区。页面只负责内容区里的东西。
import { Suspense, useEffect, useMemo, useRef, useState } from 'react'
import {
  Link,
  Navigate,
  Outlet,
  useMatch,
  useLocation,
  useNavigate,
  useNavigation as useRouterNavigation,
} from '@/lib/router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, loginUrl, useMe, type Navigation } from '@/lib/auth'
import { envKeys, normalizeEnvClass, useEnvId, useEnvironments } from '@/lib/env'
import { readPref, writePref } from '@/lib/prefs'
import { api, enc, resetLastPermVersion, setUnauthenticatedHandler } from '@/lib/request/client'
import { allPages, findNav, navHref } from '../nav'
import { useAuthzSync } from './authzSync'
import { SettingsTarget, MemberTarget } from './EnvSwitcher'
import { Topbar } from './Topbar'
import { UserMenu } from './UserMenu'
import { Logo } from '@/domain/Logo/Logo'
import { cn } from '@/lib/utils'
import { PanelLeftClose, PanelLeftOpen } from 'lucide-react'
import { PageMetaProvider, usePageMeta, type Crumb } from '@/lib/page/meta'
import { recordVisit, SearchPalette } from './SearchPalette'
import { Sidebar, visibleNav } from './Sidebar'
import { Button, Drawer, IconButton, Notice, PageState } from '@/kit'
import { useMedia, usePhone, useViewportMarks } from '@/lib/compat/useMedia'
import { TabBar } from './TabBar'

export type ShellScope = 'env' | 'platform'

const memberPath = '/console/admin/environments/:id/:section'

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  if (target.isContentEditable) return true
  const tag = target.tagName
  return (
    tag === 'INPUT' ||
    tag === 'TEXTAREA' ||
    tag === 'SELECT' ||
    !!target.closest('[contenteditable="true"], [role="textbox"]')
  )
}

export function AppShell({ scope }: { scope: ShellScope }) {
  const me = useMe()
  const qc = useQueryClient()
  const section = useMatch(memberPath)?.params
  const memberEnv =
    section && ['members', 'apps'].includes(section.section ?? '') ? section.id : undefined
  const user = me.data?.user
  const actorIdentity = user?.id ? JSON.stringify([user.subjectType, user.id]) : ''
  const prevActorRef = useRef(actorIdentity)
  // 同权限换号（例如另一标签页退出并登录另一个账号）时，立即清空上一账号残留业务缓存并重拉环境与导航。
  useEffect(() => {
    const prev = prevActorRef.current
    if (prev && actorIdentity && prev !== actorIdentity) {
      qc.removeQueries({
        predicate: (q) => q.queryKey[0] !== 'auth' && q.queryKey[0] !== 'environments',
      })
      void qc.invalidateQueries({ queryKey: envKeys.list })
      void qc.invalidateQueries({ queryKey: ['auth', 'navigation'] })
    }
    if (actorIdentity) prevActorRef.current = actorIdentity
  }, [actorIdentity, qc])

  const context = JSON.stringify([user?.subjectType, user?.id, user?.isAdmin, memberEnv])
  return (
    <PageMetaProvider key={context}>
      <ShellInner scope={scope} memberEnv={memberEnv} identified={!!actorIdentity} />
    </PageMetaProvider>
  )
}

function ShellInner({
  scope,
  memberEnv,
  identified,
}: {
  scope: ShellScope
  memberEnv?: string
  /** 外层已经知道是谁在用。没定之前不读导航也不打开页面：身份一定，这一份外壳就会整个重建，打开的页面会跟着重来 */
  identified: boolean
}) {
  const env = useEnvId()
  const location = useLocation()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const routerNav = useRouterNavigation()
  const me = useMe()
  const envs = useEnvironments()
  const platform = scope === 'platform'
  const navEnv = memberEnv ?? env ?? envs.data?.[0]?.id
  const owner = JSON.stringify([me.data?.user.subjectType, me.data?.user.id])
  const { checkAuthz } = useAuthzSync(!!me.data?.user.id)
  // 同环境内路由切换时静默核对权限版本，避免切到刚被撤权的同环境菜单页时沿用旧缓存。
  useEffect(() => {
    if (me.data?.user.id) checkAuthz()
  }, [location.pathname, me.data?.user.id, checkAuthz])

  // 进入或切回环境时重新核对权限；同主体同环境已完成首次核对后，后台权限重校验不卸载 Outlet，避免丢失页面输入。
  const scopeKey = `${owner}:${navEnv ?? ''}`
  const [settledScope, setSettledScope] = useState<string>('')
  const navigation = useQuery({
    queryKey: authKeys.navigation(navEnv ?? ''),
    enabled: identified && !!me.data?.user.id && !me.error && envs.isSuccess,
    queryFn: ({ signal }) =>
      api.get<Navigation>('/me/navigation', {
        query: { environment: navEnv ?? '' },
        signal,
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
        get skipAuthRedirect() {
          return signal.aborted
        },
      }),
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const data = navigation.data
  const navMatches =
    identified &&
    !me.error &&
    !!me.data?.user.id &&
    envs.isSuccess &&
    navigation.isSuccess &&
    data?.environmentId === (navEnv ?? '') &&
    Array.isArray(data.items) &&
    Array.isArray(data.permissions)
  const navSettled = navMatches && navigation.fetchStatus === 'idle'
  useEffect(() => {
    if (navSettled) setSettledScope((prev) => (prev === scopeKey ? prev : scopeKey))
  }, [navSettled, scopeKey])
  const ready = navSettled || (navMatches && settledScope === scopeKey)
  const granted = ready && (!env || envs.data?.some((e) => e.id === env)) ? data : undefined
  const { extra } = usePageMeta()

  // 会话失效（含旧会话 401）：先中止并清空残留缓存再跳登录页（DESIGN.md「数据层」错误模型）
  useEffect(() => {
    setUnauthenticatedHandler(() => {
      resetLastPermVersion()
      void qc.cancelQueries()
      const here = location.pathname + location.search
      navigate(loginUrl(here), { replace: true })
      window.setTimeout(() => qc.clear(), 0)
    })
    return () => setUnauthenticatedHandler(null)
  }, [location.pathname, location.search, navigate, qc])

  // 侧栏折叠：宽屏记在本地偏好；992–1199 默认折叠但点击可临时展开/收起；更窄收进抽屉
  const narrow = useMedia('(max-width: 991px)')
  useViewportMarks()
  const phone = usePhone()
  const medium = useMedia('(max-width: 1199px)')
  const [collapsedPref, setCollapsedPref] = useState(() => readPref('sidebarCollapsed', false))
  const [mediumExpanded, setMediumExpanded] = useState(false)
  const [drawerOpen, setDrawerOpen] = useState(false)
  useEffect(() => {
    setMediumExpanded(false)
  }, [medium])
  const collapsed = !narrow && (medium ? !mediumExpanded : collapsedPref)
  const toggleNav = () => {
    if (narrow) setDrawerOpen(true)
    else if (medium) setMediumExpanded((v) => !v)
    else {
      setCollapsedPref((v) => {
        writePref('sidebarCollapsed', !v)
        return !v
      })
    }
  }

  const currentEnv = envs.data?.find((e) => e.id === env)
  const envGone = !platform && !!env && envs.isSuccess && !currentEnv
  const canSearch = ready && !envGone

  // Ctrl / ⌘ + K 打开搜索面板（DESIGN.md「键盘与可访问性」：输入框内不触发全局快捷键）
  const [searchOpen, setSearchOpen] = useState(false)
  useEffect(() => {
    if (!canSearch) setSearchOpen(false)
  }, [canSearch])
  const openSearch = () => {
    if (!canSearch) return
    setSearchOpen(true)
    checkAuthz()
  }
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'k') {
        if (isEditableTarget(e.target) || !canSearch) return
        e.preventDefault()
        setSearchOpen(true)
        checkAuthz()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [canSearch, checkAuthz])

  const permissions = useMemo(() => new Set(granted?.permissions ?? []), [granted])
  const visible = useMemo(() => visibleNav(granted?.items, permissions), [granted, permissions])

  // 面包屑：分组 / 页面 / 对象 / 子页（同步菜单管理自定义显示名称）
  const current = useMemo(() => findNav(location.pathname), [location.pathname])
  const resolvedCurrent = useMemo(() => {
    if (!current) return null
    const vg = visible.find((g) => g.group.key === current.group.key)
    const vi = current.item ? vg?.children.find((c) => c.item.key === current.item?.key) : undefined
    return {
      groupLabel: vg?.label ?? current.group.label,
      itemLabel: current.item ? (vi?.label ?? current.item.label) : undefined,
      siblings: vg?.children ?? [],
    }
  }, [current, visible])
  // 从详情点回列表时带上列表原来的筛选和页码
  const [listSearch, setListSearch] = useState<Record<string, string>>({})
  const listPath = current?.item ? navHref(current.group, current.item, env) : undefined
  useEffect(() => {
    if (listPath && location.pathname === listPath)
      setListSearch((prev) =>
        prev[listPath] === location.search ? prev : { ...prev, [listPath]: location.search },
      )
  }, [listPath, location.pathname, location.search])
  const crumbs: Crumb[] = useMemo(() => {
    const out: Crumb[] = []
    if (location.pathname.startsWith('/account')) {
      out.push({ label: msg.shell.nav.account, to: '/account/profile' })
    } else if (location.pathname.startsWith('/console/help')) {
      out.push({ label: msg.shell.header.manual })
    } else if (location.pathname.startsWith('/console/components')) {
      out.push({ label: msg.shell.nav.components })
    } else if (
      current &&
      resolvedCurrent &&
      (!memberEnv || permissions.has('system.environment:read'))
    ) {
      if (current.item && resolvedCurrent.itemLabel) {
        const to = navHref(current.group, current.item, env)
        out.push({
          label: resolvedCurrent.groupLabel,
          menu: resolvedCurrent.siblings.map((c) => ({
            label: c.label,
            to: navHref(current.group, c.item, env),
            current: c.item.key === current.item?.key,
          })),
        })
        out.push({ label: resolvedCurrent.itemLabel, to: to + (listSearch[to] ?? '') })
      } else {
        out.push({ label: resolvedCurrent.groupLabel, to: navHref(current.group, null, env) })
      }
    }
    if (granted) for (const c of extra) out.push(c)
    return out
  }, [
    location.pathname,
    current,
    resolvedCurrent,
    extra,
    env,
    granted,
    memberEnv,
    permissions,
    listSearch,
  ])
  const stayWhere = resolvedCurrent
    ? resolvedCurrent.itemLabel
      ? `${resolvedCurrent.groupLabel} › ${resolvedCurrent.itemLabel}`
      : resolvedCurrent.groupLabel
    : undefined

  // 文档标题：“当前项 · 上一级 · 运维平台”
  useEffect(() => {
    const parts = crumbs
      .slice(-2)
      .reverse()
      .map((c) => c.label)
    document.title = [...parts, msg.common.product].join(msg.common.titleSep)
  }, [crumbs])

  const canRecord = visible.some(
    (g) =>
      g.group.key === current?.group.key &&
      (!current.item || g.children.some((c) => c.item.key === current.item?.key)),
  )
  // 最近访问（搜索面板用）
  useEffect(() => {
    const last = crumbs[crumbs.length - 1]
    if (canRecord && last) {
      // 对象页记“对象 · 页面”，普通页面只记页面名
      const label =
        extra.length > 0 && crumbs.length >= 2
          ? `${last.label}${msg.common.titleSep}${crumbs[crumbs.length - 2]?.label ?? ''}`
          : last.label
      recordVisit({ owner, env: navEnv ?? '', path: location.pathname + location.search, label })
    }
  }, [crumbs, extra.length, location.pathname, location.search, canRecord, owner, navEnv])

  // 须改密（临时密码或密码过期）：前端只放行改密页（页面设计「首次改密」）
  if (me.data && (me.data.security?.mustChangePassword || me.data.security?.passwordExpired)) {
    return <Navigate to="/login" replace />
  }

  const production = !platform && normalizeEnvClass(currentEnv?.class) === 'production'
  // 地址环境已失权时，总览链接与“切换环境”按钮切往首个仍可访问的环境（无环境时落到平台空态页），不能死循环跳回失权环境。
  const homeEnv = (currentEnv ? env : undefined) ?? envs.data?.[0]?.id
  const homeHref = homeEnv ? `/console/env/${enc(homeEnv)}/home` : '/console/admin'

  const searchable = allPages().flatMap((p) => {
    const group = visible.find((g) => g.group.key === p.group.key)
    const item = group?.children.find((c) => c.item.key === p.item?.key)
    if (!group || (p.item && !item)) return []
    return [{ ...p, group: { ...p.group, label: group.label }, label: item?.label ?? group.label }]
  })

  const nav = (onNavigate?: () => void) => (
    <Sidebar
      env={navEnv}
      collapsed={collapsed && !onNavigate}
      navItems={granted?.items}
      permissions={permissions}
      onNavigate={onNavigate}
    />
  )
  const progress = (
    <div
      className="absolute inset-x-0 top-14 z-40 h-0.5 overflow-hidden"
      role="progressbar"
      aria-label={msg.common.loading}
    >
      <div className="h-full w-2/5 animate-route-progress bg-primary" />
    </div>
  )
  const memberTarget =
    currentEnv &&
    !permissions.has('system.environment:read') &&
    granted?.envPermissions?.includes('env.member:write') &&
    permissions.has('env.member:write')
      ? env
      : undefined
  const settingsTarget =
    currentEnv &&
    granted?.envPermissions?.includes('env.settings:write') &&
    permissions.has('env.settings:write')
      ? env
      : undefined

  return (
    <div className="fixed inset-0 flex" data-shell={collapsed ? 'collapsed' : 'expanded'}>
      <a
        href="#hi-main"
        className="fixed left-3 top-3 z-50 -translate-y-[200%] rounded-md border bg-card px-3 py-2 text-sm shadow-pop focus:translate-y-0"
      >
        {msg.shell.header.skipToMain}
      </a>
      {!narrow && (
        <aside
          className={cn(
            'flex shrink-0 flex-col border-r border-shell-border bg-shell text-shell-foreground transition-[width] duration-200',
            collapsed ? 'w-sidebar-collapsed' : 'w-sidebar',
          )}
        >
          <Brand to={homeHref} collapsed={collapsed} />
          {nav()}
          <div
            className={cn(
              'flex shrink-0 gap-1 border-t border-shell-border p-2',
              collapsed ? 'flex-col items-center' : 'items-center px-3',
            )}
          >
            <UserMenu user={me.data?.user} collapsed={collapsed} />
            <IconButton
              label={msg.shell.header.toggleNav}
              icon={collapsed ? <PanelLeftOpen aria-hidden /> : <PanelLeftClose aria-hidden />}
              aria-expanded={!collapsed}
              onClick={toggleNav}
              className="text-shell-muted"
            />
          </div>
        </aside>
      )}
      <div className="relative flex min-w-0 flex-1 flex-col">
        <MemberTarget.Provider value={memberTarget}>
          <SettingsTarget.Provider value={settingsTarget}>
            <Topbar
              crumbs={crumbs}
              env={env}
              platform={platform}
              production={production}
              canManageEnvs={searchable.some((p) => p.key === 'admin.environments')}
              stayWhere={stayWhere}
              onOpenNav={narrow ? toggleNav : undefined}
              onOpenSearch={openSearch}
              onOpenEnvSwitcher={checkAuthz}
            />
          </SettingsTarget.Provider>
        </MemberTarget.Provider>
        {routerNav.state === 'loading' && progress}
        <main
          id="hi-main"
          tabIndex={-1}
          // 整页只剩一个状态（读取失败、没权限）时，它自己就是一张卡，不直接写在底色上
          className="flex min-h-0 min-w-0 flex-1 flex-col gap-4 overflow-auto p-4 focus:outline-none max-md:gap-3 max-md:p-3 [&>[data-block-state]]:flex-1 [&>[data-block-state]]:rounded-xl [&>[data-block-state]]:border [&>[data-block-state]]:bg-card [html[data-actionbar]_&]:max-md:pb-20"
        >
          {envGone ? (
            <PageState
              kind="envGone"
              actions={
                <Button variant="outline" onClick={() => navigate(homeHref)}>
                  {msg.shell.states.switchEnv}
                </Button>
              }
            />
          ) : envs.isLoading || (!ready && navigation.isFetching) ? (
            progress
          ) : !ready ? (
            <PageState
              kind="error"
              actions={
                <Button
                  variant="outline"
                  onClick={() => void (me.error ? me : envs.error ? envs : navigation).refetch()}
                >
                  {msg.common.retry}
                </Button>
              }
            />
          ) : (
            <>
              {currentEnv?.maintenanceReadOnly && (
                <Notice type="warning" title={msg.shell.maintenance.title}>
                  {msg.shell.maintenance.body}
                </Notice>
              )}
              <Suspense fallback={progress}>
                <Outlet />
              </Suspense>
            </>
          )}
        </main>
        {phone && (
          <TabBar
            homeHref={homeHref}
            onMenu={() => setDrawerOpen(true)}
            onSearch={openSearch}
            menuOpen={drawerOpen}
          />
        )}
      </div>
      {narrow && (
        <Drawer
          open={drawerOpen}
          side="left"
          size={272}
          title={msg.common.product}
          onClose={() => setDrawerOpen(false)}
          flush
          bodyClassName="overflow-y-auto"
          className="bg-shell"
        >
          {nav(() => setDrawerOpen(false))}
          <div className="flex shrink-0 border-t border-shell-border p-2">
            <UserMenu user={me.data?.user} onNavigate={() => setDrawerOpen(false)} />
          </div>
        </Drawer>
      )}
      {canSearch && (
        <SearchPalette
          key={navEnv}
          owner={owner}
          open={searchOpen}
          onClose={() => setSearchOpen(false)}
          pages={searchable}
          permissions={permissions}
          env={navEnv}
        />
      )}
    </div>
  )
}

function Brand({ to, collapsed }: { to: string; collapsed: boolean }) {
  return (
    <div className={cn('flex h-14 shrink-0 items-center px-4', collapsed && 'justify-center px-0')}>
      <Link
        to={to}
        aria-label={msg.shell.header.home}
        className="flex min-w-0 items-center gap-2.5 rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <Logo size={24} />
        {!collapsed && <span className="truncate text-15 font-semibold">{msg.common.product}</span>}
      </Link>
    </div>
  )
}
