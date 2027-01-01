// Inspect only the disposable server provisioned by menu_test.go.in.
const fs = require('node:fs'),
  path = require('node:path'),
  crypto = require('node:crypto')
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright')
const { layout, wording, classify } = require('./rules.cjs')
const measure = require('./measure.cjs')
let cfg = { profiles: [], base: '' },
  root = ''
const viewports = [
  [1280, 720],
  [1366, 768],
  [1536, 864],
  [1920, 1080],
]
let profiles = [],
  filter = []
const clean = (s) => redact(s, cfg)
const redact = (s, config) =>
  config.profiles
    .reduce((t, p) => t.replaceAll(p.password, '[masked]'), String(s))
    .replace(
      /\b(?:postgres(?:ql)?|jdbc):\S+|\b(?:password|cookie|token|authorization)\s*[:=]\s*\S+/gi,
      '[masked]',
    )
    .replaceAll(config.base, '[loopback]')
    .replace(/\s+/g, ' ')
    .slice(0, 300)
const sha = (x) => crypto.createHash('sha256').update(x).digest('hex')
const sleep = (ms) => new Promise((done) => setTimeout(done, ms))
const begin = Date.now()
const state = {
  profiles: [],
  rows: [],
  globalIssues: [],
  incomplete: [],
  expected: 0,
  viewports,
  filter,
  started: new Date().toISOString(),
}
const save = (file, data) => {
  const b = JSON.stringify(data, null, 2)
  if (cfg.profiles.some((p) => b.includes(p.password))) throw Error('sensitive evidence blocked')
  fs.writeFileSync(path.join(root, file), b + '\n')
}
const progress = (...txt) =>
  fs.appendFileSync(path.join(root, 'walk.log'), [new Date().toISOString(), ...txt.map(clean)].join(' ') + '\n')
const fault = (where, message) => {
  state.globalIssues.push({ where, message: clean(message) })
  progress('issue', where, message)
}
const missing = (where, message) => {
  state.incomplete.push({ where, message: clean(message) })
  progress('incomplete', where, message)
}
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b)
const sorted = (a) => [...new Set(a || [])].sort()
const navOf = (p) => p.getByRole('navigation', { name: '主导航', exact: true })
const fields = () => ({ requests: [], pageErrors: [], console: [], actions: [] })
const requireThat = (v, m) => {
  if (!v) throw Error(m)
}
const codeOf = (e) => clean(e.message).slice(0, 210)
const envPrefix = (env) => '/console/env/' + encodeURIComponent(env) + '/'
function leaves(nodes) {
  return nodes.flatMap((g) =>
    g.children?.length
      ? g.children.map((c) => ({ ...c, group: g.name, parent: g.key }))
      : [{ ...g, group: '', parent: '' }],
  )
}
function monitor(page, initial, env, config = cfg) {
  const clean = (s) => redact(s, config)
  let row = initial,
    stamp = Date.now()
  const active = new Map()
  page.on('pageerror', (e) => row.pageErrors.push(codeOf(e)))
  page.on('crash', () => row.pageErrors.push('page crash'))
  page.on('console', (msg) => {
    if (msg.type() !== 'error') return
    const t = clean(msg.text())
    if (
      row.phase === 'login' &&
      !row.submitted &&
      t.includes('401') &&
      new URL(msg.location().url || config.base, config.base).pathname === '/api/v1/me'
    )
      return
    row.console.push(t)
  })
  page.on('request', (r) => {
    const u = new URL(r.url()),
      api = u.pathname.startsWith('/api/'),
      method = r.method()
    const rec = { path: clean(u.pathname), method, status: null }
    if (row.phase === 'login' && method === 'GET' && u.pathname === '/api/v1/me' && !row.submitted)
      rec.beforeLogin = true
    if (u.origin !== config.base) rec.external = true
    if (['fetch', 'xhr', 'eventsource'].includes(r.resourceType()) && !u.pathname.startsWith('/api/v1/'))
      rec.apiOutsideV1 = true
    if (
      env &&
      u.pathname.startsWith('/api/v1/environments/') &&
      !u.pathname.startsWith('/api/v1/environments/' + encodeURIComponent(env) + '/') &&
      u.pathname !== '/api/v1/environments/' + encodeURIComponent(env)
    )
      rec.wrongEnvironment = true
    active.set(r, { record: rec, row, start: Date.now(), track: r.resourceType() !== 'eventsource' })
    if (api || rec.apiOutsideV1 || rec.external) row.requests.push(rec)
    stamp = Date.now()
  })
  page.on('response', (res) => {
    const item = active.get(res.request())
    if (!item) return
    const e = item.record
    e.status = res.status()
    if (e.status >= 400 && !item.row.requests.includes(e)) item.row.requests.push(e)
  })
  const end = (r, failed) => {
    const item = active.get(r)
    if (!item) return
    active.delete(r)
    const e = item.record
    e.ms = Date.now() - item.start
    if (failed) {
      e.failed = clean(r.failure()?.errorText || 'failed')
      e.aborted = e.failed === 'net::ERR_ABORTED' && !e.external
      if (!item.row.requests.includes(e)) item.row.requests.push(e)
    }
    stamp = Date.now()
  }
  page.on('requestfinished', (r) => end(r, false))
  page.on('requestfailed', (r) => end(r, true))
  return {
    set(r) {
      row = r
      stamp = Date.now()
    },
    // Screenshots and focus changes can start requests after ready(). Keep
    // their original owners, including requests from earlier rows or bootstrap.
    async close(timeoutMs = 2000) {
      const deadline = Date.now() + timeoutMs
      let timersPaused = false
      stamp = Date.now()
      for (;;) {
        const pending = [...active.values()].filter((e) => e.track || e.record.status === null)
        const now = Date.now()
        if (!pending.length && now - stamp >= 160) {
          if (timersPaused) break
          // Once all measurements and outstanding requests have settled, stop
          // periodic refreshes racing page.close(). Drain requests that began
          // while pausing. Network events and the timeout use the Node clock.
          const cdp = await page.context().newCDPSession(page)
          await cdp.send('Emulation.setVirtualTimePolicy', { policy: 'pause' })
          timersPaused = true
          stamp = Date.now()
          continue
        }
        if (now >= deadline) {
          // Closing the page can turn a timeout into ERR_ABORTED. Preserve
          // the failure even if that event arrives during teardown.
          if (!pending.length) row.actions.push('notSettled')
          for (const { row: owner, record } of pending) {
            owner.actions.push(record.status === null ? 'noResponse' : 'notSettled')
          }
          break
        }
        await sleep(Math.min(25, deadline - now))
      }
      await page.close()
    },
    async ready() {
      const t = Date.now()
      await page.evaluate(() => document.fonts.ready.then(() => true))
      let last = ''
      while (Date.now() - t < 6500) {
        await sleep(75)
        const current = await page.evaluate(() => {
          const el = document.querySelector('main')
          if (
            !el ||
            !el.innerText.trim() ||
            document.querySelector(
              'main [aria-busy="true"],main [data-skeleton],main [role="progressbar"]',
            )
          )
            return ''
          return [
            location.pathname,
            el.innerText.length,
            el.scrollHeight,
            el.childElementCount,
            el.querySelectorAll('tr').length,
          ].join('/')
        })
        if (
          current &&
          current === last &&
          Date.now() - stamp >= 160 &&
          ![...active.values()].some((e) => e.row === row && e.track)
        )
          return
        last = current
      }
      row.actions.push('notSettled')
    },
  }
}
async function get(ctx, suffix) {
  const res = await ctx.request.get(cfg.base + '/api/v1' + suffix, { maxRedirects: 0, timeout: 9000 })
  if (res.status() !== 200) throw Error('GET ' + suffix + ' HTTP ' + res.status())
  return res.json()
}
function checkAccess(profile, envs, me, nav, perms) {
  const where = profile.role
  function expect(ok, label) {
    if (!ok) fault(where, label)
  }
  const read = where === 'read'
  expect(me.user?.username === profile.username && me.user?.isAdmin === !read, '账号身份不匹配')
  expect(perms.isPlatformAdmin === !read && (!read || perms.level === 'read'), '权限级别与夹具不匹配')
  expect(
    envs.some((e) => e.id === profile.env && e.selected),
    '登录选中环境与授权清单不一致',
  )
  expect(nav.environmentId === profile.env && perms.environment === profile.env, '权限与导航不属于已选环境')
  const p = sorted(perms.platformPermissions),
    e = sorted(perms.envPermissions)
  expect(
    same(p, sorted(nav.platformPermissions)) &&
      same(e, sorted(nav.envPermissions)) &&
      same(sorted([...p, ...e]), sorted(nav.permissions)),
    '导航权限与独立权限接口不一致',
  )
  const expected = cfg.catalog.filter((d) =>
    d.anyEnvRead
      ? e.some((x) => x.endsWith(':read'))
      : d.requiredPermissions?.some((x) => (d.scope === 'platform' ? p : e).includes(x)),
  )
  const flat = leaves(nav.items),
    keys = flat.map((x) => x.key)
  expect(
    same(sorted(keys), sorted(expected.map((d) => d.key))),
    '授权叶子与菜单不一致 ' +
      JSON.stringify({
        missing: expected.filter((d) => !keys.includes(d.key)).map((d) => d.key),
        extra: keys.filter((k) => !expected.find((d) => d.key === k)),
      }),
  )
  expect(keys.length === new Set(keys).size, '重复菜单键')
  if (read) expect(!nav.items.some((g) => ['system', 'audit'].includes(g.key)), '只读成员出现平台或审计入口')
  else
    expect(
      flat.length ===
        cfg.catalog.filter((d) => d.parentKey || d.anyEnvRead || d.requiredPermissions?.length).length,
      '管理员新装菜单缺页',
    )
  for (const node of flat) {
    const d = cfg.catalog.find((d) => d.key === node.key)
    expect(
      d &&
        d.scope === node.scope &&
        (d.parentKey || '') === node.parent &&
        node.name === d.defaultName &&
        node.path === d.path.replace('{env}', encodeURIComponent(profile.env)),
      '目录、名称、范围或层级不一致 ' + node.key,
    )
  }
  profile.access = {
    platformAdmin: perms.isPlatformAdmin,
    level: perms.level,
    platform: p,
    environment: e,
    expected: expected.map((x) => x.key),
  }
  profile.server = nav.items
  profile.count = {
    top: nav.items.length,
    children: nav.items.reduce((n, g) => n + (g.children?.length || 0), 0),
    leaves: flat.length,
  }
  return flat
}
async function authorize(browser, user) {
  const ctx = await browser.newContext({
    locale: 'zh-CN',
    timezoneId: 'Asia/Tokyo',
    viewport: { width: 1536, height: 864 },
    serviceWorkers: 'block',
  })
  await ctx.route('**/*', (r) => (new URL(r.request().url()).origin === cfg.base ? r.continue() : r.abort()))
  const page = await ctx.newPage()
  const login = { ...fields(), phase: 'login' },
    profile = { role: user.role, username: user.username, login, windows: [] }
  state.profiles.push(profile)
  const m = monitor(page, login)
  page.setDefaultTimeout(9500)
  await page.goto(cfg.base + '/console', { waitUntil: 'domcontentloaded' })
  await page.locator('input[autocomplete=username]').fill(user.username)
  await page.locator('input[autocomplete=current-password]').fill(user.password)
  login.submitted = true
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.url() === cfg.base + '/api/v1/login' && r.request().method() === 'POST'),
    page.getByRole('button', { name: '登录', exact: true }).click(),
  ])
  requireThat(res.ok(), '登录 HTTP ' + res.status())
  await navOf(page).waitFor()
  await m.ready()
  const me = await get(ctx, '/me'),
    envs = await get(ctx, '/environments')
  const selected = envs.find((x) => x.selected)
  requireThat(selected && selected.id === cfg.environment && envs.length === 1, '初装环境范围异常')
  profile.env = selected.id
  profile.envName = selected.name
  const q = '?environment=' + encodeURIComponent(profile.env)
  const tree = await get(ctx, '/me/navigation' + q),
    permissions = await get(ctx, '/me/permissions' + q)
  const all = checkAccess(profile, envs, me, tree, permissions)
  const rows = all.filter((x) => !filter.length || filter.includes(x.key))
  profile.selected = rows.map((x) => x.key)
  state.expected += rows.length * viewports.length
  await m.close()
  login.anonymous401 = login.requests.filter((x) => x.beforeLogin && x.status === 401).length
  const loginIssues = classify({
    ...login,
    requests: login.requests.filter((x) => !(x.beforeLogin && x.status === 401)),
  })
  if (loginIssues.length) fault(user.role, '登录阶段 ' + loginIssues.join(','))
  progress(user.role, JSON.stringify(profile.count), 'selected', rows.length)
  return { ctx, profile, rows }
}

async function toggle(nav, label, keyboard = false) {
  const button = nav.getByRole('button', { name: label, exact: true })
  if ((await button.getAttribute('aria-expanded')) !== 'true') {
    if (keyboard) {
      await button.focus()
      await button.press('Enter')
    } else await button.click()
  }
  await nav.getByRole('button', { name: label, expanded: true, exact: true }).waitFor()
}
async function discover(page, profile, scope) {
  const nav = navOf(page)
  await nav.getByRole('link').first().waitFor()
  const direct = profile.server.filter((g) => !g.children?.length)
  const all = profile.server.map((g) => g.name)
  const observed = await nav.locator('button[aria-expanded],a').allInnerTexts()
  scope.top = observed
  if (!same(all, observed)) fault(scope.where, '侧栏一级入口或顺序与授权不一致 ' + observed.join('/'))
  const map = new Map()
  const inspect = async (group, children) => {
    const links = await nav
      .getByRole('link')
      .evaluateAll((nodes) => nodes.map((n) => ({ name: n.innerText.trim(), href: n.getAttribute('href') })))
    const list = group ? links.filter((x) => !direct.some((d) => d.name === x.name)) : links
    scope.groups.push({ group, links: list })
    if (
      !same(
        list.map((x) => x.name),
        children.map((x) => x.name),
      )
    )
      fault(scope.where, '可见入口与授权不一致 ' + group + ' ' + list.map((x) => x.name).join('/'))
    for (const child of children) {
      const item = list.find((x) => x.name === child.name)
      if (item && item.href) map.set(child.key, item.href)
    }
  }
  await inspect('', direct)
  for (const group of profile.server.filter((g) => g.children?.length)) {
    try {
      await toggle(nav, group.name, true)
      if ((await nav.locator('[aria-expanded=true]').count()) !== 1) fault(scope.where, '分组展开数异常')
      await inspect(group.name, group.children)
    } catch (e) {
      fault(scope.where, group.name + ' ' + codeOf(e))
    }
  }
  if (map.size !== new Set(map.values()).size) fault(scope.where, '多个菜单链接指向同一路径')
  return map
}
async function inspect(page, profile, entry, href, row, m, env) {
  const nav = navOf(page)
  const prefix = entry.scope === 'platform' ? '/console/admin/' : envPrefix(env)
  requireThat(
    href && href.startsWith(prefix) && new URL(href, cfg.base).origin === cfg.base,
    '缺少真实授权链接或链接范围错误',
  )
  if (entry.group) await toggle(nav, entry.group)
  const link = nav.getByRole('link', { name: entry.name, exact: true })
  requireThat((await link.getAttribute('href')) === href, '菜单地址发生变化')
  await link.focus()
  await link.press('Enter')
  row.keyboard = true
  await page
    .waitForURL((u) => u.pathname === href || u.pathname.startsWith(href + '/'), { timeout: 3400 })
    .catch(() => row.actions.push('route'))
  // Wait for React lazy-route transition to commit the new active sidebar link before
  // settling; timeout falls through so broken activeLink/breadcrumb are still reported.
  await page
    .waitForFunction(
      (expectedHref) =>
        document.querySelector('nav[aria-label="主导航"] a[aria-current="page"]')?.getAttribute('href') ===
        expectedHref,
      href,
      { timeout: 3400 },
    )
    .catch(() => {})
  await m.ready()
  const raw = await page.evaluate(measure)
  row.route = clean(new URL(page.url()).pathname)
  const { text, hints, inputs, shellText, slots, ...metrics } = raw
  for (const c of metrics.occluded) c.action = clean(c.action)
  row.metrics = metrics
  row.layout = layout(raw)
  const wordingResult = wording([text, ...hints, ...inputs, raw.title, raw.crumb, shellText], entry.key, slots)
  row.hits = wordingResult.hits.map((x) => ({ type: x.type, token: clean(x.token), sample: clean(x.sample) }))
  row.allowed = wordingResult.allowed
  row.textSha256 = sha(text)
  if (raw.current !== href || raw.linkName !== entry.name) row.actions.push('activeLink')
  if (!raw.crumb.includes(entry.name) || !raw.heading) row.actions.push('breadcrumb')
  if (!raw.scope.includes(entry.scope === 'platform' ? '全局' : profile.envName))
    row.actions.push('environment')
  if (row.route !== href && !row.route.startsWith(href + '/')) row.actions.push('route')
  if (raw.width !== row.width || raw.height !== row.height) row.actions.push('viewport')
}
async function wheelCheck(page, row) {
  // A real wheel event must reach the form. Do not programmatically reveal
  // hidden fields, focus buttons or submit the configuration.
  const clipped = row.metrics?.clipped
  if (!clipped?.length || !row.metrics.occluded?.length) return
  const panel = clipped[0]
  const x = panel.left + Math.floor(panel.width * 0.68),
    y = panel.top + Math.floor(panel.height * 0.52)
  await page.mouse.move(x, y)
  await page.mouse.wheel(0, Math.max(1000, panel.dy + panel.height))
  await sleep(350)
  const m = await page.evaluate(measure)
  row.wheel = {
    x,
    y,
    before: row.metrics.occluded.map((v) => v.top),
    after: m.occluded.map((v) => v.top),
    stillClipped: m.occluded
      .filter((v) => v.action)
      .map((v) => ({ action: clean(v.action), top: v.top, panelBottom: v.panelBottom })),
    nested: m.nested.length,
    scrolls: m.vertical.length,
  }
  await capture(page, row, true)
}
function maskLocatorsOf(page) {
  return [
    page.locator(
      'input[type=password],input[autocomplete=current-password],input[autocomplete=username],input[type=hidden]:visible',
    ),
    page.getByText(/jdbc:postgresql|postgres:\/\//i),
  ]
}
async function screenshotWithMaskFallback(page, opts, maskLocators) {
  try {
    return await page.screenshot({ ...opts, mask: maskLocators })
  } catch (e) {
    // Chromium 92 keeps ShadowRoot.adoptedStyleSheets frozen, so Playwright's Highlight
    // overlay fails on Array.push when any mask locator matches. Fall back to temporary
    // fixed DOM masks over the exact same locator rects and clean them up immediately.
    if (!/adoptedStyleSheets|object is not extensible|Highlight/i.test(String(e))) throw e
    const rects = []
    for (const loc of maskLocators) {
      const boxes = await loc.evaluateAll((els) =>
        els
          .map((el) => {
            const r = el.getBoundingClientRect()
            return r.width > 0 && r.height > 0 ? { x: r.left, y: r.top, w: r.width, h: r.height } : null
          })
          .filter(Boolean),
      )
      rects.push(...boxes)
    }
    await page.evaluate((boxes) => {
      for (const box of boxes) {
        const div = document.createElement('div')
        div.setAttribute('data-w14-mask', '1')
        div.style.cssText = [
          'position:fixed',
          `left:${box.x}px`,
          `top:${box.y}px`,
          `width:${box.w}px`,
          `height:${box.h}px`,
          'background:#ff00ff',
          'z-index:2147483647',
          'pointer-events:none',
        ].join(';')
        document.body.appendChild(div)
      }
    }, rects)
    try {
      return await page.screenshot(opts)
    } finally {
      await page.evaluate(() => {
        for (const el of document.querySelectorAll('[data-w14-mask="1"]')) el.remove()
      })
    }
  }
}
async function capture(page, row, after = false) {
  const name =
    row.role +
    '-' +
    row.key.replace(/[^a-zA-Z0-9.-]/g, '-') +
    '-' +
    row.width +
    (after ? '-wheel' : '') +
    '.jpg'
  const bytes = await screenshotWithMaskFallback(
    page,
    {
      type: 'jpeg',
      quality: 82,
      animations: 'disabled',
      timeout: 6000,
    },
    maskLocatorsOf(page),
  )
  const target = after ? row.wheel : row
  target.shot = 'shots/' + name
  target.shotSha256 = sha(bytes)
  fs.writeFileSync(path.join(root, target.shot), bytes)
}
async function scan({ ctx, profile, rows }, [width, height]) {
  const where = profile.role + '-' + width
  const scope = { ...fields(), where, width, height, groups: [] }
  profile.windows.push(scope)
  const page = await ctx.newPage()
  page.setDefaultTimeout(3500)
  const m = monitor(page, scope, profile.env)
  try {
    await page.setViewportSize({ width, height })
    // A fresh page at each width exercises responsive first render and independent queries.
    await page.goto(cfg.base + '/console', { waitUntil: 'domcontentloaded', timeout: 14000 })
    await navOf(page).waitFor({ timeout: 10000 })
    await m.ready()
    const links = await discover(page, profile, scope)
    for (const entry of rows) {
      const start = Date.now()
      const row = {
        ...fields(),
        role: profile.role,
        env: profile.env,
        width,
        height,
        key: entry.key,
        name: entry.name,
        group: entry.group,
        scope: entry.scope,
        href: links.get(entry.key) || '',
        serverPath: entry.path,
        started: new Date().toISOString(),
      }
      m.set(row)
      try {
        await inspect(page, profile, entry, row.href, row, m, profile.env)
      } catch (e) {
        row.actions.push('accessFailed')
        row.detail = codeOf(e)
        missing(where + '/' + entry.key, row.detail)
      }
      try {
        await capture(page, row)
        await wheelCheck(page, row)
      } catch (e) {
        row.actions.push('screenshot')
        missing(where + '/' + entry.key, codeOf(e))
      }
      row.ms = Date.now() - start
      row.issues = classify(row)
      state.rows.push(row)
      progress(where, entry.key, row.ms, row.issues.join(',') || 'OK')
      m.set(scope)
    }
  } catch (e) {
    missing(where, codeOf(e))
  } finally {
    await m.close().catch((e) => missing(where, codeOf(e)))
    const issues = classify(scope)
    if (issues.length) fault(where, '侧栏和初始加载 ' + issues.join(','))
  }
}

async function main() {
  requireThat(
    /^http:\/\/127\.0\.0\.1:\d+$/.test(cfg.base) && Number(new URL(cfg.base).port) >= 20000,
    '非临时回环实例',
  )
  fs.mkdirSync(path.join(root, 'shots'))
  const extraArgs = (process.env.CHROME_ARGS || '').split(/\s+/).filter(Boolean)
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN,
    headless: true,
    args: [
      '--disable-dev-shm-usage',
      '--disable-background-networking',
      '--disable-component-update',
      '--no-first-run',
      ...extraArgs,
    ],
  })
  state.browser = browser.version()
  try {
    for (const user of profiles) {
      try {
        const granted = await authorize(browser, user)
        try {
          if (granted.rows.length)
            for (let i = 0; i < viewports.length; i += 2)
              await Promise.all(viewports.slice(i, i + 2).map((v) => scan(granted, v)))
        } finally {
          await granted.ctx.close()
        }
      } catch (e) {
        missing(user.role, codeOf(e))
      }
      save('profiles.json', state.profiles)
    }
  } finally {
    await browser.close()
  }
}
function finish() {
  const { rows, profiles } = state
  rows.sort((a, b) => a.role.localeCompare(b.role) || a.width - b.width || a.key.localeCompare(b.key))
  for (const row of rows) row.issues = classify(row)
  // Always account for the bootstrap, even if overview rendering reuses cached state.
  for (const p of profiles)
    for (const w of p.windows) {
      const home = rows.find((r) => r.role === p.role && r.width === w.width && r.key === 'overview')
      if (home) home.bootstrapReference = w.where
    }
  const seen = new Set(rows.map((r) => r.role + '|' + r.width + '|' + r.key))
  if (seen.size !== state.expected || seen.size !== rows.length || !rows.length)
    missing('matrix', '覆盖矩阵数量不符')
  for (const p of profiles)
    for (const k of p.selected || [])
      for (const [width] of viewports)
        if (!seen.has(p.role + '|' + width + '|' + k)) missing(p.role + '|' + width, k)
  for (const key of filter) if (!rows.some((x) => x.key === key)) missing('filter', key)
  const passed = rows.filter((r) => !r.issues.length).length
  const counts = {}
  for (const row of rows) for (const code of row.issues) counts[code] = (counts[code] || 0) + 1
  const browserExit = state.incomplete.length ? 2 : 0
  const result = {
    expected: state.expected,
    executed: rows.length,
    passed,
    failed: rows.length - passed,
    skipped: Math.max(state.expected - rows.length, 0),
    pageErrors: rows.reduce((n, r) => n + r.pageErrors.length, 0),
    browserExit,
    counts,
    globalIssues: state.globalIssues.length,
    incomplete: state.incomplete.length,
    browser: state.browser,
    started: state.started,
    seconds: (Date.now() - begin) / 1000,
    viewports,
    filter,
  }
  save('catalog.json', cfg.catalog)
  save('matrix.json', rows)
  save('profiles.json', profiles)
  save('issues.json', {
    global: state.globalIssues,
    incomplete: state.incomplete,
    findings: rows
      .filter((r) => r.issues.length)
      .map((r) => ({ role: r.role, key: r.key, width: r.width, issues: r.issues, shot: r.shot })),
  })
  save('result.json', result)
  process.exitCode = browserExit
}
module.exports = { maskLocatorsOf, screenshotWithMaskFallback, monitor }
if (require.main === module) {
  cfg = JSON.parse(fs.readFileSync(0, 'utf8'))
  root = process.env.QA_OUT
  profiles = cfg.profiles.filter((x) => process.env.W14_ROLE === 'all' || x.role === process.env.W14_ROLE)
  filter = (process.env.W14_ONLY || '').split(',').filter(Boolean)
  main()
    .catch((e) => missing('browser', codeOf(e)))
    .finally(finish)
}
