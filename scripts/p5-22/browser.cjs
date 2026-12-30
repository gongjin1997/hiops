// Based on the original #8 sample workflow. All state-changing delivery actions
// are browser interactions. The Node control pipe only asks Go for read-only data.
const fs = require('node:fs'),
  path = require('node:path')
const { chromium } = require(process.env.PLAYWRIGHT_MODULE)
const { isDeepStrictEqual: same } = require('node:util')
const { createInterface } = require('node:readline')
const stream = createInterface({ input: process.stdin, crlfDelay: Infinity })
const lines = stream[Symbol.asyncIterator]()
async function receive() {
  const { value, done } = await lines.next()
  if (done || !value || value === 'null') throw Error('database snapshot unavailable')
  return JSON.parse(value)
}
async function query(id) {
  process.stdout.write(JSON.stringify({ project: id }) + '\n')
  return receive()
}
async function netControl(action) {
  process.stdout.write(JSON.stringify({ action }) + '\n')
  return receive()
}
const root = process.env.QA_OUT,
  mode = process.env.QA_CASE
let cfg,
  base,
  env,
  ui,
  api,
  observe,
  phase = 'init',
  screens = [],
  steps = [],
  checks = [],
  requests = [],
  exportsSeen = [],
  evidence = {}
const expected = {
  '01-deploy': '空库部署 1.0.0，6 项成功，5 份节点安装文件与 1 条种子记录',
  '02-upgrade': '页面保存 ORDER_RATE_LIMIT=250，3 项滚动升级，3 项不变，两批不重叠',
  '03-scale-out': '仅新增节点 4 订单服务，6→7',
  '04-scale-in': '待确认期间保留 7 项，手工下线并在页面确认，7→6，无卸载任务',
  '05-rollback': '回滚工程自行预检，3 项回到 1.0.0，另 3 项不变',
  '06-verify': '调测 3 项全部通过，接收 SSE，数据库有开始和完成事件',
  '07-accept': '验收后重载、重开均只读，报告和台账一致，双次导出相同',
  stop: '运行时停止 cfg-core，后端给出原因，页面显示，节点进程退出且失败项不入账',
  retry: 'report-worker 失败，页面显示后端原因，解除故障后只重试未完成项并成功',
  disconnect: '实时切断 sample-node-1 网络后停止，待核对拦重试、断网核对不变，复网后进程退出并原号重试成功',
}
const selected = mode === 'seven' ? Object.keys(expected).slice(0, 7) : [mode]
const delay = (ms) => new Promise((r) => setTimeout(r, ms))
let page,
  ctx,
  br,
  latest = null,
  history = [],
  seen = [],
  project = '',
  sse = 0,
  errors = 0
const clean = (s) =>
  String(s)
    .replaceAll(cfg.login, '[masked]')
    .replaceAll(cfg.redact, '[masked]')
    .replaceAll(cfg.stage, '[stage]')
    .replace(/(?:jdbc:|postgres(?:ql)?:\/\/)\S+|(?:password|token|cookie|authorization)[=: ]+\S+/gi, '[masked]')
    .replace(/[\r\n]+/g, ' ')
const log = (...a) =>
  fs.appendFileSync(
    path.join(root, 'browser.log'),
    [new Date().toISOString(), phase, ...a.map(clean)].join(' ') + '\n',
  )
function write(name, data) {
  const str = JSON.stringify(data, null, 2)
  if ([cfg.login, cfg.redact].some((s) => str.includes(s))) throw Error('unsafe evidence rejected')
  fs.writeFileSync(path.join(root, name), str + '\n')
}
const prechecks = {}
const button = (name, n = page) => n.getByRole('button', { name, exact: typeof name === 'string' }).last()
const row = (q, n = page) => n.getByRole('row', { name: new RegExp(q) }).last()
const dlg = () => page.getByRole('dialog').last()
const text = () => page.locator('body').innerText({ timeout: 10000 })
const wait = async (pred, ms = 15000) => {
  let until = Date.now() + ms
  while (!pred() && Date.now() < until) await delay(120)
  if (!pred()) throw Error('timeout condition')
}
const save = async (name) => {
  if (!/^[\w-]+$/.test(name)) throw Error('file name')
  await page.screenshot({
    path: path.join(root, name + '.png'),
    mask: [
      page.locator('input[type=password]'),
      page.locator('input[autocomplete=current-password]'),
      page.locator('code'),
      page.getByText(/jdbc:postgresql|postgres:\/\//i),
      page.locator('input[autocomplete=username]'),
    ],
    timeout: 15000,
  })
  screens.push(name + '.png')
  log('shot', name)
}
const go = async (suffix, versionId) => {
  if (!/^(?:projects|versions)(?:\/[a-z0-9_-]+)*$/.test(suffix))
    throw Error('invalid page')
  const params=versionId?'?'+new URLSearchParams({versionId}):''
  await page.goto(ui + suffix + params, { waitUntil: 'domcontentloaded' })
  await delay(520)
}
async function pageAct(verb, regex, action) {
  const resp = page
    .waitForResponse((r) => r.request().method() === verb && regex.test(new URL(r.url()).pathname), {
      timeout: 22000,
    })
    .catch(() => null)
  await action()
  const r = await resp
  if (!r || !r.ok()) throw Error('page act ' + regex + ' HTTP ' + (r?.status() || 'absent'))
  const expectedCode = /\/(projects|prechecks)$/.test(new URL(r.url()).pathname)
    ? 201
    : /\/actions\/(start|verify|retry)$/.test(new URL(r.url()).pathname)
      ? 202
      : 200
  check(r.status() === expectedCode, verb + ' ' + regex + ' HTTP ' + expectedCode)
  requests.push({ phase, verb, path: new URL(r.url()).pathname, status: r.status() })
  await delay(360)
  return r.json().catch(() => ({}))
}
async function readInventory() {
  return (await jsonRead(api + '/site/inventory?product=sample-erp')).items || []
}
async function step(k) {
  if (!/^[a-z_]+$/.test(k) || !project) throw Error('no project')
  const link = page.locator('a[href$="/' + k + '"]').last()
  if (await link.count()) await link.click()
  else await go('projects/' + project + '/' + k)
  await delay(420)
}
async function create(scenario, ver, title) {
  latest = null
  project = ''
  await go('projects/new')
  await page
    .getByRole('radio', { name: new RegExp('^' + scenario) })
    .first()
    .click()
  await page.locator('[data-form-field="name"] input').fill(title)
  if (ver) {
    await page.locator('[data-form-field="targetVersionId"]').getByRole('combobox').click()
    await page
      .locator('[role="option"]:visible')
      .filter({ hasText: 'sample-erp · ' + ver })
      .first()
      .click()
  } else {
    await page.locator('[data-form-field="product"]').getByRole('combobox').click()
    await page.locator('[role="option"]:visible').filter({ hasText: 'sample-erp' }).first().click()
  }
  const p = await pageAct('POST', /\/delivery\/projects$/, () => button('创建工程').click())
  project = p.id
  log('created', title, p.scenario, p.targetVersion)
  await wait(() => latest?.id === p.id)
}
async function plan() {
  const p = await pageAct('POST', /\/plan$/, () => button('生成计划').click())
  log(
    'plan',
    p.executableCount,
    p.skippedCount,
    ...(p.items || []).map((i) => [i.serviceName, i.targetKey, i.action, i.fromVersion, i.toVersion].join('/')),
  )
}
async function pre() {
  const isRollback = latest?.scenario === 'rollback'
  const current = page.url()
  const sent = page
    .waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/site/prechecks'), { timeout: 22000 })
    .catch(() => null)
  const p = await pageAct('POST', /\/site\/prechecks$/, () => button(/^(执行检查|重新检查)$/).click())
  const req = await sent
  if (isRollback)
    check(
      req?.postDataJSON().versionId === cfg.ids['1.0.0'] &&
        page.url() === current &&
        current.includes('/' + project + '/precheck') &&
        !!p.gateSatisfied,
      'same rollback page POST for 1.0.0',
    )
  else check(!!p.gateSatisfied, 'precheck satisfied')
  prechecks[project] = {
    id: p.id || null,
    versionId: req?.postDataJSON()?.versionId,
    passed: p.passedCount,
    failed: p.failedCount,
    warnings: p.warningCount,
    gate: p.gateSatisfied,
  }
  log('precheck', p.gateSatisfied, p.passedCount, p.failedCount, p.warningCount)
}
async function start() {
  await button('开始执行').click()
  await pageAct('POST', /\/actions\/start$/, () => button('开始执行', dlg()).click())
}
async function settle() {
  await wait(
    () =>
      (latest &&
        ['pending_verification', 'pending_acceptance', 'accepted', 'failed', 'stopped'].includes(latest.status) &&
        (!verifyStart || latest.summary?.canAccept || latest.status === 'failed')) ||
      (latest?.planItems?.some((i) => i.executionStatus === 'pending_manual_confirm') &&
        latest?.planItems?.every((i) => !['running', 'pending'].includes(i.executionStatus))),
    90000,
  )
  if (latest.status === 'failed' || latest.status === 'stopped')
    throw Error('unexpected ' + latest.status + ' in ' + phase)
  check(
    latest.status === 'pending_verification' ||
    latest.status === 'pending_acceptance' ||
      latest.planItems?.some((i) => i.executionStatus === 'pending_manual_confirm'),
    'execution settled as expected',
  )
  await delay(380)
  log('settled', latest.status, 'sse', sse, JSON.stringify(latest.summary))
}
async function param(versionId) {
  await go('projects/planning/service', versionId)
  await button('修改', row('ORDER_RATE_LIMIT')).click()
  await dlg().getByRole('textbox').last().fill('250')
  await pageAct('PUT', /\/site\/plan$/, () => button('保存', dlg()).click())
  check(
    (await row('ORDER_RATE_LIMIT').innerText()).includes('250'),
    'saved parameter displayed on service parameter page',
  )
}
async function hosts(add, versionId) {
  await go('projects/planning', versionId)
  await button('编辑规划', row('order-api')).click()
  await dlg()
    .locator('[data-form-field="replicas"] input')
    .fill(add ? '3' : '2')
  await button('更改', dlg()).click()
  await delay(550)
  const r = row('sample-node-4', dlg())
  const check = r.getByRole('checkbox')
  if ((await check.isChecked()) !== add) await check.click()
  await button('确定', dlg()).click()
  await delay(400)
  await pageAct('PUT', /\/site\/plan$/, () => button('保存', dlg()).click())
  log('hosts saved', await row('order-api').innerText())
}
const hash = (data) => require('node:crypto').createHash('sha256').update(data).digest('hex')
let lastJSON = '',
  snapshot = {},
  problems = [],
  verifyStart = null,
  verifyReceived = 0,
  traces = [],
  expectedVer = ''
function check(ok, what) {
  checks.push({ phase, ok: !!ok, what: clean(what) })
  log(ok ? 'CHECK OK' : 'CHECK FAILED', what)
  if (!ok) problems.push(what)
}
function tree() {
  const t = {}
  function add(a) {
    for (const i of a || []) {
      t[i.key] = i.status
      add(i.children)
    }
  }
  add(latest?.stepTree)
  return t
}
const markers = async () => {
  log(
    'tree',
    JSON.stringify(tree()),
    'allowed',
    latest?.allowedActions?.join(',') || '-',
    'readOnly',
    !!latest?.readOnly,
    'actual buttons',
    await page
      .getByRole('button', {
        name: /^(开始执行|重试未完成项|执行调测|验收|确认已下线|停止执行|生成计划|执行检查|重新检查)$/,
      })
      .allTextContents(),
  )
}
async function details() {
  let r = await ctx.request.get(api + '/delivery/projects/' + project)
  if (!r.ok()) throw Error('read details ' + r.status())
  return await r.json()
}
async function audit(stage) {
  await delay(620)
  await markers()
  const d = await details(),
    t = tree(),
    state = latest.status,
    i = latest.planItems || [],
    manual = i.find((r) => r.action === 'remove'),
    txt = await text()
  const n = async (name) => page.getByRole('button', { name, exact: typeof name === 'string' }).count()
  check(
    d.id === latest.id && d.status === state && d.summary?.succeededItems === latest.summary?.succeededItems,
    stage + ' browser GET vs refreshed detail',
  )
  if (stage === 'pending') {
    check(
      t.execute === 'active' &&
        t.deploy_run === 'active' &&
        state === 'running' &&
        !latest.summary?.canAccept &&
        latest.summary?.failedItems === 0,
      stage + ' parent and child active with no failure',
    )
    check(
      manual?.executionStatus === 'pending_manual_confirm' &&
        !manual.scriptName &&
        !manual.executionStepId &&
        manual.targetKey === 'sample-node-4' &&
        (await n('确认已下线')) === 1 &&
        (await n('重试未完成项')) === 0 &&
        (await n('验收')) === 0 &&
        !latest.allowedActions?.some((a) => ['retry', 'accept', 'start'].includes(a)),
      stage + ' confirmation only',
    )
    check(!/0 项失败|重试未完成项/.test(txt) && txt.includes('待人工确认'), stage + ' visible state')
    await button('确认已下线').scrollIntoViewIfNeeded()
  }
  if (stage === 'confirmed') {
    check(
      t.execute === 'done' &&
        t.deploy_run === 'done' &&
        manual.executionStatus === 'succeeded' &&
        state === 'pending_acceptance',
      stage + ' parent/child and execution status',
    )
    check(
      (await n('确认已下线')) === 0 && (await n('重试未完成项')) === 0 && !txt.includes('待人工确认'),
      stage + ' no stale actions',
    )
    await row('sample-node-4').scrollIntoViewIfNeeded()
  }
  if (stage === 'before-check') {
    const todo = [...new Set(i.filter((x) => x.action === 'rollback').map((x) => x.toVersionId))]
    check(
      todo.length === 1 &&
        todo[0] === cfg.ids['1.0.0'] &&
        i.filter((x) => x.action === 'rollback').length === 3,
      stage + ' rollback 3 items to 1.0.0, 1 version',
    )
    check(
      new URL(page.url()).pathname.includes('/' + project + '/') &&
        latest.scenario === 'rollback' &&
        (await n(/^(执行检查|重新检查)$/)) === 1 &&
        (await n('开始执行')) === 0,
      stage + ' own rollback page check control',
    )
    await button(/^(执行检查|重新检查)$/).scrollIntoViewIfNeeded()
  }
  if (stage === 'after-check') {
    check(
      t.precheck === 'done' && latest.allowedActions?.includes('start') && (await n('开始执行')) === 1,
      'own rollback check satisfied, start allowed',
    )
  }
  if (stage === 'verify') {
    check(
      state === 'pending_acceptance' &&
        latest.summary?.checksPassed === 3 &&
        latest.summary?.checksFailed === 0 &&
        latest.summary?.canAccept &&
        t.verify === 'done',
      'verify 3 passed, 0 failed, can accept',
    )
    check(
      traces.slice(verifyStart).includes('verify.started') && verifyReceived > 0,
      'verification events and detail re-read after SSE',
    )
    log('verify-event-names', traces.slice(verifyStart).join(','), 'GETs since verification', verifyReceived)
  }
  if (stage === 'sealed') {
    check(
      state === 'accepted' &&
        latest.readOnly &&
        Object.values(t).every((v) => v === 'done') &&
        t.precheck === 'done' &&
        t.accept === 'done' &&
        t.deploy_run === 'done' &&
        t.verify === 'done' &&
        !latest.allowedActions?.length,
      'read-only reload, all steps done',
    )
    check(
      !/回滚前检查\s*进行中/.test(txt) &&
        txt.includes('工程已结束，只读') &&
        txt.includes('1.0.0') &&
        (await n('开始执行')) === 0 &&
        (await n('验收')) === 0 &&
        (await n('执行调测')) === 0,
      'reloaded UI read-only, version visible',
    )
  }
}
async function jsonRead(addr) {
  const r = await ctx.request.get(addr)
  if (!r.ok()) throw Error('readback ' + new URL(addr).pathname + ' ' + r.status())
  return await r.json()
}
async function checkReport() {
  const p = await details()
  const r = await jsonRead(api + '/delivery/projects/' + project + '/acceptance-report')
  const v = await jsonRead(base + '/api/v1/system/product-versions/' + cfg.ids['1.0.0'])
  const s = r.snapshot,
    b = s.rollbackVersions?.[0]
  const hashOK = (x) => /^[0-9a-f]{64}$/.test(x)
  check(
    hashOK(v.manifestSha256) &&
      v.manifestSha256 === cfg.kits['1.0.0'].manifest &&
      s.rollbackVersions?.length === 1 &&
      [r, s, b].every(
        (o) => o?.version === '1.0.0' && o.versionId === v.id && o.manifestDigest === v.manifestSha256,
      ),
    'top-level and snapshot version + manifest + per-version evidence',
  )
  check(
    hashOK(r.planDigest) &&
      hashOK(r.reportDigest) &&
      r.planDigest === s.planDigest &&
      r.planDigest === p.planDigest &&
      p.acceptanceReportId === r.id,
    'sealed plan and report digest',
  )
  log(
    'report',
    r.version,
    s.version,
    'manifest',
    v.manifestSha256?.slice(0, 14),
    'plan',
    r.planDigest.slice(0, 14),
    'report',
    r.reportDigest.slice(0, 14),
    'items',
    s.items.length,
    'artifacts',
    s.artifacts?.length,
  )
  const active = s.items.filter((it) => it.action === 'rollback')
  check(
    s.items.length === 6 &&
      active.length === 3 &&
      active.every(
        (i) =>
          b?.planItemIds.includes(i.id) &&
          i.toVersionId === v.id &&
          i.checkStatus === 'passed' &&
          i.executionStatus === 'succeeded' &&
          i.fromVersion === '1.1.0' &&
          i.toVersion === '1.0.0',
      ) &&
      b.planItemIds.length === 3,
    'all report items trace to the executed version',
  )
  const expected = v.services
    .filter((sv) => active.some((i) => i.serviceName === sv.name))
    .flatMap((sv) => sv.artifactRefs.map((ref) => ({ ref, service: sv.name })))
  check(
    expected.length === 4 && s.artifacts?.length === 4 && b?.artifacts?.length === 4,
    'four artifacts for auth-svc and order-api',
  )
  for (const { ref, service } of expected) {
    const a = v.artifacts.find((a) => a.id === ref)
    const eq = (d) =>
      d.serviceName === service &&
      d.name === a?.name &&
      d.version === a?.version &&
      d.size === a?.size &&
      hashOK(d.sha256) &&
      d.sha256 === a?.checksum_sha256
    check(
      !!a && b?.artifacts.some((d) => d.artifactId === ref && eq(d)) && s.artifacts.some(eq),
      'artifact ' + service + ' ' + ref + ' sha=' + a?.checksum_sha256?.slice(0, 12),
    )
  }
  check(
    s.redactedParams.some((p) => p.key === 'DB_PASSWORD' && p.sensitive && p.value === '已设置') &&
      s.redactedParams.every((p) => !p.sensitive || p.value === '已设置') &&
      !JSON.stringify(r).includes(cfg.login) &&
      !JSON.stringify(r).includes(cfg.redact),
    'sensitive parameter redacted',
  )
  for (const ep of [api + '/delivery/ledger', base + '/api/v1/system/delivery/ledger']) {
    const ledger = await jsonRead(ep + '?product=sample-erp&version=1.0.0&scenario=rollback')
    const rows = ledger.items.filter((l) => l.projectId === project)
    check(
      rows.length === 1 &&
        rows[0].version === '1.0.0' &&
        rows[0].status === 'accepted' &&
        rows[0].reportDigest === r.reportDigest &&
        rows[0].planDigest === r.planDigest,
      'ledger ' + (ep.startsWith(api) ? 'environment' : 'platform') + ' 1.0.0 digests',
    )
  }
  if (snapshot.id)
    check(JSON.stringify(snapshot) === JSON.stringify(r), 'full acceptance report stable after reopen')
  evidence = {
    reportId: r.id,
    version: r.version,
    versionId: r.versionId,
    snapshotVersion: s.version,
    manifestDigest: r.manifestDigest,
    planDigest: r.planDigest,
    reportDigest: r.reportDigest,
    artifacts: b.artifacts.map(({ serviceName, artifactId, name, version, size, sha256 }) => ({
      serviceName,
      artifactId,
      name,
      version,
      size,
      sha256,
    })),
    planItemIds: b.planItemIds,
    masked: s.redactedParams
      .filter((p) => p.sensitive)
      .map((p) => ({ key: p.key, masked: p.value === '已设置' })),
    exports: exportsSeen,
  }
  snapshot = r
}
async function waitForExportControl() {
  const control = page.getByRole('button', { name: /^(导出报告|导出 JSON)$/ }).last()
  await control.waitFor()
}
async function exportJSON() {
  const answer = ctx
    .waitForEvent('response', {
      predicate: (r) => r.url().includes('/acceptance-report?format=json'),
      timeout: 10000,
    })
    .catch(() => null)
  const before = new Set(ctx.pages())
  const direct = page.getByRole('button', { name: '导出 JSON', exact: true })
  if (await direct.count()) {
    await direct.last().click()
  } else {
    await page.getByRole('button', { name: '导出报告' }).last().click()
    const item = page.getByRole('menuitem', { name: '导出 JSON' }).last()
    await item.waitFor({ state: 'visible', timeout: 3500 })
    await item.click()
  }
  const res = await answer
  if (!res) throw Error('actual report export absent')
  const bytes = await res.body()
  const obj = JSON.parse(bytes.toString())
  const digest = hash(bytes)
  check(
    res.status() === 200 &&
      obj.reportDigest === snapshot.reportDigest &&
      JSON.stringify(obj) === JSON.stringify(snapshot),
    'exported JSON matches readback',
  )
  log('export JSON', res.status(), bytes.length, 'sha256', digest.slice(0, 16))
  if (lastJSON) check(lastJSON === digest, 'two separately exported JSON byte hashes identical')
  exportsSeen.push({ bytes: bytes.length, sha256: digest })
  lastJSON = digest
  await delay(260)
  for (const p of ctx.pages()) if (!before.has(p)) await p.close()
}
async function layout() {
  const prev = page.viewportSize()
  for (const [width, height] of [
    [1280, 720],
    [1366, 768],
    [1536, 864],
    [1920, 1080],
  ]) {
    await page.setViewportSize({ width, height })
    await delay(260)
    const res = await page.evaluate(() => {
      const doc = document.scrollingElement,
        main = document.querySelector('main'),
        card = main?.querySelector('[data-panel="card"]') || main?.firstElementChild,
        body =
          main?.querySelector('[data-split-pane="main"] [data-panel-body]') ||
          card?.querySelector('[data-panel-body]') ||
          card
      const x = [...(main?.querySelectorAll('*') || [])].filter(
        (el) =>
          ['auto', 'scroll'].includes(getComputedStyle(el).overflowX) &&
          el.clientWidth &&
          el.scrollWidth - el.clientWidth > 1,
      )
      const m = {
        docX: doc.scrollWidth - doc.clientWidth,
        docY: doc.scrollHeight - doc.clientHeight,
        mainX: main ? main.scrollWidth - main.clientWidth : 999,
        mainY: main ? main.scrollHeight - main.clientHeight : 999,
        x: x.map((el) => el.innerText.slice(0, 24) + ' +' + (el.scrollWidth - el.clientWidth)),
        bottom: card ? Math.round(innerHeight - card.getBoundingClientRect().bottom) : -1,
        bodyHeight: body ? body.scrollHeight - body.clientHeight : 0,
      }
      if (body) {
        const orig = body.scrollTop
        body.scrollTop = body.scrollHeight
        m.scroll = body.scrollTop
        body.scrollTop = orig
      } else {
        m.scroll = 0
      }
      return m
    })
    check(
      !res.docX &&
        !res.docY &&
        res.mainX <= 1 &&
        res.mainY <= 1 &&
        !res.x.length &&
        res.bottom >= 12 &&
        res.bottom <= 24 &&
        Math.abs(res.scroll - res.bodyHeight) < 2,
      'layout ' + width + 'x' + height + ' ' + JSON.stringify(res),
    )
  }
  await page.setViewportSize(prev)
  await delay(340)
}
async function open() {
  if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base) || +new URL(base).port < 20000)
    throw Error('refuse external URL')
  br = await chromium.launch({
    executablePath: process.env.CHROME_BIN,
    headless: true,
    args: [
      '--disable-dev-shm-usage',
      '--disable-background-networking',
      '--no-first-run',
      '--disable-component-update',
    ],
  })
  ctx = await br.newContext({
    viewport: { width: 1536, height: 864 },
    locale: 'zh-CN',
    serviceWorkers: 'block',
  })
  await ctx.route('**/*', (r) => (new URL(r.request().url()).origin === base ? r.continue() : r.abort()))
  page = await ctx.newPage()
  page.setDefaultTimeout(22000)
  page.setDefaultNavigationTimeout(35000)
  page.on('pageerror', (e) => {
    log('pageError', e.message.slice(0, 240))
    errors++
  })
  page.on('response', async (r) => {
    const u = new URL(r.url()),
      p = u.pathname,
      method = r.request().method()
    if (!p.startsWith('/api/v1/')) return
    if (method !== 'GET' || r.status() >= 400 || p.endsWith('/events')) log('http', method, p, r.status())
    if (r.status() >= 400 && !p.includes('login') && !p.includes('password')) {
      const x = await r.json().catch(() => null)
      if (x) log('response', String(x.message || x.error?.message || '').slice(0, 220))
    }
    if (r.ok() && method === 'GET' && /\/delivery\/projects\/[a-z0-9_-]+$/i.test(p)) {
      const x = await r.json().catch(() => null)
      if (x && x.id && (!project || x.id === project)) {
        latest = x
        if (verifyStart !== null && sse > verifyStart) verifyReceived++
        const state = [
          x.name,
          x.status,
          x.currentStep,
          x.summary?.succeededItems,
          x.summary?.failedItems,
          x.summary?.unconfirmedItems,
          x.summary?.canAccept,
        ].join('/')
        if (history.at(-1) !== state) {
          history.push(state)
          log('detail', state, 'after SSE', sse)
        }
      }
    }
  })
  const cdp = await ctx.newCDPSession(page)
  await cdp.send('Network.enable')
  cdp.on('Network.eventSourceMessageReceived', (e) => {
    sse++
    traces.push(e.eventName)
    if (!seen.includes(e.eventName)) {
      seen.push(e.eventName)
      log('event', e.eventName)
    }
  })
  await page.goto(base + '/console')
  await page.locator('input[autocomplete=username]').waitFor({ timeout: 25000 })
  await page.locator('input[autocomplete=username]').fill('admin')
  await page.locator('input[autocomplete=current-password]').fill(cfg.login)
  await button('登录').click()
  await page.waitForURL((u) => u.pathname.includes('/console/env/'), { timeout: 25000 })
  log('login ok', br.version(), (await page.title()).slice(0, 42))
  await go('projects')
  check((await readInventory()).length === 0, 'empty live inventory at login')
  await save('00-fresh-login')
}

async function launch(scenario, version, title) {
  await create(scenario, version, title)
  await plan()
  if (scenario === '回滚') {
    await save('05-scene')
    await step('precheck')
    await audit('before-check')
    await save('05-precheck-before')
    await pre()
    await audit('after-check')
    await layout()
    await save('05-precheck-after')
  } else {
    await step('precheck')
    await pre()
  }
  await step('deploy_run')
  await start()
}

async function normal(n, before) {
  const specs = [
    null,
    ['全量部署', '1.0.0', 'A-01-部署'],
    ['补丁升级', '1.1.0', 'A-02-滚动升级'],
    ['规格扩容', '1.1.0', 'A-03-扩容'],
    ['补丁升级', '1.1.0', 'A-04-缩容'],
    ['回滚', null, 'A-05-回滚'],
  ]
  const extra = {}
  if (n <= 5) {
    if (n === 2) {
      await param(cfg.ids[specs[n][1]])
      await save('02-parameter')
    }
    if (n === 3 || n === 4) await hosts(n === 3, cfg.ids[specs[n][1]])
    await launch(...specs[n])
    if (n === 2) await save('02-rolling')
    await settle()
    if (n === 4) {
      await audit('pending')
      await layout()
      await button('确认已下线').scrollIntoViewIfNeeded()
      await save('04-scale-in-pending')
      extra.pending = await observe.frame(project, 'pending')
      check(
        same(extra.pending.inventory, before.inventory) && extra.pending.db.removed === 0,
        'node 4 still in ledger before confirmation',
      )
      observe.removeFourth(extra.pending)
      const btn = button('确认已下线')
      await btn.focus()
      await page.keyboard.press('Enter')
      await dlg().waitFor()
      await dlg().getByRole('textbox').last().fill('样例订单脚本已退出，节点四样例已人工下线，文件已归档')
      await pageAct('POST', /\/actions\/confirm-removed$/, () => button('确认已下线', dlg()).press('Enter'))
      await wait(() => latest?.status === 'pending_acceptance')
      await audit('confirmed')
    }
    await save(phase)
  } else if (n === 6) {
    await step('verify')
    verifyStart = sse
    await pageAct('POST', /\/actions\/verify$/, () => button('执行调测').click())
    await settle()
    await audit('verify')
    extra.sse = { frames: traces.slice(verifyStart), refreshes: verifyReceived }
    await save(phase)
  } else {
    await step('accept')
    await button('验收').click()
    await pageAct('POST', /\/actions\/accept$/, () => button('验收', dlg()).click())
    await wait(() => latest?.status === 'accepted')
    await waitForExportControl()
    await checkReport()
    await exportJSON()
    await save('07-accepted')
    await page.reload()
    await waitForExportControl()
    await audit('sealed')
    await checkReport()
    await exportJSON()
    await save('07-reloaded')
    await go('projects/ledger')
    await row('A-05-回滚').waitFor()
    check((await row('A-05-回滚').innerText()).includes('1.0.0'), 'UI delivery ledger version')
    await save('07-ledger')
    await go('projects')
    await page.getByText('A-05-回滚', { exact: true }).last().click()
    await delay(550)
    await step('accept')
    await waitForExportControl()
    await audit('sealed')
    await checkReport()
    await save('07-reopened')
    extra.report = evidence
  }
  return extra
}

// Match the backend's actual per-target error on the same visible row.
// A static toast, translated status or the original planning reason is not proof.
async function reason(service) {
  // The response can arrive before React paints the rows or closes the modal.
  // Match one visible row to the same plan item revision, even when the Agent
  // confirms cancellation while the stop response is being rendered.
  const line = row(service)
  const normal = (s) => s.replace(/\s+/g, ' ').trim()
  const until = Date.now() + 6000
  const item = () => latest?.planItems?.find((i) => i.serviceName === service)
  let result
  do {
    const fromUI = item()
    const source = (fromUI?.lastError || '').trim()
    const actual = (await line.isVisible()) ? await line.innerText({ timeout: 1000 }) : ''
    const current = item()
    const matches =
      !!source &&
      fromUI.id === current?.id &&
      fromUI.executionStatus === current?.executionStatus &&
      source === current?.lastError?.trim() &&
      normal(actual).includes(normal(source))
    result = {
      service,
      status: fromUI?.executionStatus,
      backendLastError: clean(source),
      visible: clean(actual.slice(0, 650)),
      matches,
    }
    if (matches) {
      await line.scrollIntoViewIfNeeded()
      const cell = line.getByRole('cell').filter({ hasText: source }).last()
      result.cellTitle = (await cell.count()) ? clean((await cell.getAttribute('title')) || '') : ''
      return result
    }
    await delay(100)
  } while (Date.now() < until)
  return result
}

// Long reasons are elided in the table. Capture the actual product tooltip, too.
async function verifyTooltip(id, info) {
  try {
    await page.getByText('蜂窝', { exact: true }).last().click({ timeout: 3000 })
    const cell = page.locator('g[id="hex-' + id + '"]')
    await cell.hover({ timeout: 3000 })
    const tip = page.locator('[data-hex-why]').last()
    await tip.waitFor({ state: 'visible', timeout: 2500 })
    info.tooltip = clean((await tip.innerText()).trim())
    check(
      info.matches && info.backendLastError === info.tooltip,
      mode + ' visible tooltip matches backend reason',
    )
    await save(mode + '-reason')
  } catch (e) {
    check(false, 'tooltip check ' + clean(e.message).slice(0, 160))
  } finally {
    const table = page.getByText('表格', { exact: true }).last()
    if (await table.count()) await table.click({ timeout: 3000 })
  }
}

async function stopCase() {
  await launch('全量部署', '1.0.0', 'A-停止')
  await wait(
    () => latest?.status === 'running' && observe.attempts().some((x) => x.service === 'cfg-core' && x.running),
    65000,
  )
  await button('停止执行').waitFor()
  check(
    !(await page.getByRole('button', { name: /^(暂停|继续|放弃工程)$/ }).count()),
    'running shows stop, no pause/resume/abandon',
  )
  const inflight = await observe.frame(project, 'stop-running')
  check(
    inflight.hosts.attempts.some((a) => a.service === 'cfg-core' && a.running) &&
      inflight.db.targets.some(
        (t) => t.service === 'cfg-core' && t.type === 'script' && t.status === 'running',
      ),
    'observed live target and script before stop',
  )
  await save('stop-running')
  await button('停止执行').click()
  const t = Date.now()
  const reply = await pageAct('POST', /\/actions\/stop$/, () => button('停止执行', dlg()).click())
  // Measure exit independently of the cost of browser rendering and screenshots.
  const [elapsed, initial] = await Promise.all([
    wait(() => !observe.attempts().some((x) => x.service === 'cfg-core' && x.running), 15000).then(
      () => Date.now() - t,
    ),
    (async () => {
      await wait(() => latest?.status === 'stopped')
      const observed = await reason('cfg-core')
      await save('stop-requested')
      return observed
    })(),
  ])
  const immediate = reply.planItems?.find((i) => i.serviceName === 'cfg-core')
  check(elapsed <= 10000, 'stop acknowledgement and observed process exit within 10s')
  await waitForDetail(
    (p) =>
      p.status === 'stopped' &&
      p.planItems.some((i) => i.serviceName === 'cfg-core' && i.executionStatus === 'cancelled'),
    20000,
  )
  const final = await reason('cfg-core')
  const cancelled = await reason('auth-svc')
  await save('stop-settled')
  check(
    reply.status === 'stopped' && (await text()).includes('已停止'),
    'page and stop response both show stopped',
  )
  check(
    cancelled.matches && cancelled.status === 'cancelled' && cancelled.backendLastError === '操作员停止执行',
    'durable backend reason on the undispatched auth-svc target',
  )
  check(
    immediate?.executionStatus === 'unconfirmed' &&
      !!immediate?.lastError &&
      (initial.status === 'unconfirmed'
        ? initial.matches && initial.backendLastError === clean(immediate.lastError)
        : initial.status === 'cancelled' && initial.matches && cancelled.matches),
    'stop response and page show corresponding backend reason',
  )
  await verifyTooltip(latest.planItems.find((i) => i.serviceName === 'auth-svc').id, cancelled)
  return {
    inflight,
    cancelled,
    observedExitMs: elapsed,
    initial,
    final,
    stopResponse: { status: immediate?.executionStatus, lastError: clean(immediate?.lastError || '') },
  }
}

async function waitForDetail(pred, ms) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    if (pred(await details())) {
      // Deliberately reload through the UI to observe the durable terminal state.
      latest = null
      await page.reload()
      await wait(() => !!latest && pred(latest), 9000)
      await delay(650)
      return
    }
    await delay(300)
  }
  throw Error('terminal status not observed')
}

async function retryCase() {
  await launch('全量部署', '1.0.0', 'A-失败重试')
  await waitForDetail((p) => p.status === 'failed', 95000)
  const failed = await observe.frame(project, 'retry-failed')
  const failure = await reason('report-worker')
  const first = failed.project.plan.find((i) => i.serviceName === 'report-worker')
  check(
    first?.executionStatus === 'failed' &&
      failed.db.runs.some((r) => r.id === failed.project.executionRunId && r.status === 'failed') &&
      failed.hosts.attempts.some((x) => x.service === 'report-worker' && !x.running),
    'actual node failure in kernel and plan',
  )
  check(failure.matches && failure.status === 'failed', 'failure backend error is visible on report-worker row')
  check(
    !failed.inventory.some((x) => x.serviceName === 'report-worker') &&
      !failed.hosts.files.some((x) => x.service === 'report-worker'),
    'failed service not installed and not in ledger',
  )
  await save('retry-failed')
  check(
    await page.locator('footer > span').last().evaluate((el) => {
      const [a, b] = [el, el.parentElement].map((x) => x.getBoundingClientRect())
      return a.left >= b.left && a.right <= b.right
    }),
    'long failure reason stays inside the panel footer',
  )
  const target = failed.db.targets.find((t) => t.type === 'script' && t.service === 'report-worker')
  check(
    failure.backendLastError.includes('QA38_REPORT_WORKER_FAILURE') &&
      same(target?.attempts, ['failed', 'failed']),
    'injected exit 37 recorded after one automatic retry',
  )
  await verifyTooltip(first.id, failure)
  write('failure.json', { failed, failure })
  observe.release()
  await button('重试未完成项').click()
  await button('重试未完成项', dlg()).waitFor()
  await delay(380)
  await save('retry-confirm')
  await pageAct('POST', /\/actions\/retry$/, () => button('重试未完成项', dlg()).click())
  await waitForDetail((p) => p.status === 'pending_verification', 95000)
  await save('retry-after')
  const immediate = await observe.frame(project, 'retry-first-read')
  const firstRows = await rendered(immediate.project, 1)
  check(
    immediate.project.plan.every((i) => i.executionStatus === 'succeeded') &&
      immediate.project.actions.includes('verify'),
    'retry first reload: all items successful and verification available',
  )
  write('retry-first-read.json', { immediate, firstRows })
  // Retain the first result, even if a later read recovers. Wait past one
  // delivery.sync interval, then reload the actual project without a new run.
  await delay(6200)
  latest = null
  await page.reload()
  await wait(() => latest?.id === project)
  await delay(600)
  await save('retry-reloaded')
  check(
    latest.allowedActions?.includes('verify') &&
      latest.summary?.succeededItems === 6 &&
      !latest.summary?.runningItems,
    'retry delayed reload: verification available and no running item',
  )
  return { failed, failure, immediate, firstRows }
}

async function clickRowAction(service, label) {
  const r = row(service)
  await r.scrollIntoViewIfNeeded()
  const direct = r.getByRole('button', { name: label, exact: true })
  if (await direct.count()) {
    await direct.last().click()
    return
  }
  await r.getByRole('button', { name: '更多' }).last().click()
  const item = page.getByRole('menuitem', { name: label }).last()
  await item.waitFor({ state: 'visible', timeout: 3500 })
  await item.click()
}

async function disconnectCase() {
  await launch('全量部署', '1.0.0', 'A-断网恢复')
  await wait(
    () => latest?.status === 'running' && observe.attempts().some((x) => x.service === 'cfg-core' && x.running),
    65000,
  )
  const inflight = await observe.frame(project, 'disconnect-running')
  const origRunId = inflight.project.executionRunId
  check(
    !!origRunId &&
      inflight.hosts.attempts.some((a) => a.service === 'cfg-core' && a.running) &&
      inflight.db.targets.some((t) => t.service === 'cfg-core' && t.type === 'script' && t.status === 'running'),
    'disconnect: observed live cfg-core script and kernel target before network cut',
  )
  await save('disconnect-running')

  // 1. Sever real TCP network between sample-node-1 and platform server.
  const cutRes = await netControl('cut')
  check(cutRes?.cut === true, 'disconnect: TCP network proxy severed for sample-node-1')

  // 2. Request stop while sample-node-1 is network-partitioned.
  await button('停止执行').click()
  const stopReply = await pageAct('POST', /\/actions\/stop$/, () => button('停止执行', dlg()).click())
  await wait(() => latest?.status === 'stopped')
  const stopItem = stopReply.planItems?.find((i) => i.serviceName === 'cfg-core')
  check(
    stopReply.status === 'stopped' && stopItem?.executionStatus === 'unconfirmed',
    'disconnect: stop marks partitioned cfg-core as unconfirmed',
  )

  // 3. Stay partitioned >6s (past the 5s Agent cancel heartbeat) -> process stays alive & target stays unconfirmed.
  await delay(6500)
  const offlineDetail = await details()
  const offlineCfg = offlineDetail.planItems?.find((i) => i.serviceName === 'cfg-core')
  check(
    observe.attempts().some((x) => x.service === 'cfg-core' && x.running) &&
      offlineCfg?.executionStatus === 'unconfirmed' &&
      offlineDetail.summary?.unconfirmedItems === 1 &&
      !offlineDetail.allowedActions?.includes('retry'),
    'disconnect: after >6s partition cfg-core process still running, stays unconfirmed, retry disallowed',
  )
  check(
    (await page.getByRole('button', { name: '重试未完成项', exact: true }).count()) === 0,
    'disconnect: UI hides retry button while unconfirmed item exists',
  )

  // 4. Verify backend B19 guard while unconfirmed: POST /actions/retry returns HTTP 409 listing cfg-core.
  const csrf = (await ctx.cookies()).find((c) => c.name === 'hiops_csrf')?.value || ''
  const retry409 = await ctx.request.post(api + '/delivery/projects/' + project + '/actions/retry', {
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': decodeURIComponent(csrf) },
    data: {},
  })
  const retry409Text = await retry409.text()
  check(
    retry409.status() === 409 && retry409Text.includes('cfg-core') && retry409Text.includes('先对待核对项做核对'),
    'disconnect: POST /actions/retry blocked with HTTP 409 listing unconfirmed cfg-core',
  )

  // 5. Click UI "核对状态" while STILL disconnected -> MUST remain unconfirmed (B22: unknown never becomes succeeded).
  await clickRowAction('cfg-core', '核对状态')
  await dlg().waitFor()
  await dlg().getByRole('textbox').last().fill('断网期间核对节点实际状态')
  await pageAct('POST', /\/actions\/reconcile$/, () => button('核对状态', dlg()).click())
  await delay(500)
  const afterOfflineReconcile = await details()
  check(
    afterOfflineReconcile.planItems?.find((i) => i.serviceName === 'cfg-core')?.executionStatus === 'unconfirmed' &&
      afterOfflineReconcile.summary?.unconfirmedItems === 1,
    'disconnect: offline UI reconcile keeps cfg-core unconfirmed (never falsely succeeded)',
  )
  const offlineFrame = await observe.frame(project, 'disconnect-offline')
  await save('disconnect-offline-reconcile')

  // 6. Restore real TCP network -> live hiops-agent heartbeat receives cancel, kills sleep 120, reports receipt!
  const restoreT = Date.now()
  const restoreRes = await netControl('restore')
  check(restoreRes?.cut === false, 'disconnect: TCP network proxy restored for sample-node-1')
  await wait(() => !observe.attempts().some((x) => x.service === 'cfg-core' && x.running), 15000)
  const exitAfterRestoreMs = Date.now() - restoreT
  check(exitAfterRestoreMs <= 12000, 'disconnect: cfg-core process terminated within 12s after network restore')

  // Wait for cancel receipt to land on server and converge (via SyncExecution or explicit UI reconcile).
  const settleDeadline = Date.now() + 18000
  let converged = false
  while (Date.now() < settleDeadline) {
    const cur = await details()
    const item = cur.planItems?.find((i) => i.serviceName === 'cfg-core')
    if (item?.executionStatus === 'cancelled' && cur.summary?.unconfirmedItems === 0) {
      converged = true
      break
    }
    await delay(400)
  }
  if (!converged) {
    await clickRowAction('cfg-core', '核对状态')
    await dlg().waitFor()
    await dlg().getByRole('textbox').last().fill('网络恢复后核对取消回执')
    await pageAct('POST', /\/actions\/reconcile$/, () => button('核对状态', dlg()).click())
  }
  await waitForDetail(
    (p) =>
      p.status === 'stopped' &&
      p.summary?.unconfirmedItems === 0 &&
      p.planItems.some((i) => i.serviceName === 'cfg-core' && i.executionStatus === 'cancelled'),
    15000,
  )
  const reconciledFrame = await observe.frame(project, 'disconnect-reconciled')
  check(
    reconciledFrame.inventory.length === 0 && reconciledFrame.hosts.files.length === 0,
    'disconnect: zero false inventory and zero files after reconnect cancel settlement',
  )
  await save('disconnect-reconciled')

  // 7. Clear fault switch and retry on the EXACT SAME project & execution run ID!
  observe.release()
  await button('重试未完成项').click()
  await button('重试未完成项', dlg()).waitFor()
  await delay(350)
  await pageAct('POST', /\/actions\/retry$/, () => button('重试未完成项', dlg()).click())
  await waitForDetail((p) => p.status === 'pending_verification', 95000)
  await save('disconnect-recovered')

  return {
    origRunId,
    inflight,
    offlineFrame,
    reconciledFrame,
    exitAfterRestoreMs,
    guards: {
      retry409Status: retry409.status(),
    },
  }
}

function negativeChecks(a, extra) {
  const p = a.project
  if (mode === 'stop') {
    check(
      a.db.runs.some((r) => r.id === p.executionRunId && r.status === 'cancelled') &&
        a.db.events.filter((x) => x.type === 'project.stopped').length === 1,
      'cancelled kernel run and a single stop event',
    )
    check(
      p.status === 'stopped' &&
        p.plan.some((x) => x.serviceName === 'cfg-core' && x.executionStatus === 'cancelled') &&
        !a.inventory.some((x) => x.serviceName !== 'db-init') &&
        a.hosts.files.length === 0 &&
        !a.hosts.attempts.some((x) => x.running || x.service !== 'cfg-core'),
      'no false inventory, live script or downstream dispatch',
    )
  } else if (mode === 'disconnect') {
    const cfg = p.plan.find((x) => x.serviceName === 'cfg-core')
    check(
      p.status === 'pending_verification' &&
        p.plan.length === 6 &&
        p.plan.every((i) => i.executionStatus === 'succeeded') &&
        a.inventory.length === 6 &&
        a.db.runs.some((r) => r.id === p.executionRunId && r.status === 'succeeded'),
      'disconnect: all 6 items succeeded and live inventory updated 0->6 after recovery retry',
    )
    check(
      p.executionRunId === extra.origRunId &&
        cfg?.attemptCount === 2 &&
        cfg?.lastError === '' &&
        a.db.events.filter((e) => e.type === 'project.stopped').length === 1 &&
        a.db.events.filter((e) => e.type === 'item.reconciled').length >= 1 &&
        a.db.events.filter((e) => e.type === 'execution.retried').length === 1 &&
        a.db.targets.some(
          (t) =>
            t.type === 'script' &&
            t.service === 'cfg-core' &&
            same(t.attempts, ['cancelled', 'succeeded']),
        ),
      'disconnect: reused exact original executionRunId with cancelled->succeeded attempt history and reconcile/retry events',
    )
  } else {
    const fail = extra.failed
    const report = (x) => x.serviceName === 'report-worker'
    const first = fail.project.plan.find(report),
      last = p.plan.find(report)
    check(
      p.status === 'pending_verification' &&
        p.plan.length === 6 &&
        p.plan.every((i) => i.executionStatus === 'succeeded') &&
        a.inventory.length === 6 &&
        a.db.runs.some((r) => r.id === p.executionRunId && r.status === 'succeeded'),
      'successful retry and 6 successful items',
    )
    check(
      p.id === fail.project.id &&
        last.id === first.id &&
        last.attemptCount === first.attemptCount + 1 &&
        last.lastError === '' &&
        p.executionRunId === fail.project.executionRunId &&
        a.db.events.filter((e) => e.type === 'execution.retried').length === 1 &&
        a.db.targets.some(
          (t) =>
            t.type === 'script' &&
            t.service === 'report-worker' &&
            same(t.attempts, ['failed', 'failed', 'succeeded']),
        ),
      'same kernel run and plan item, manual attempt incremented, error cleared',
    )
    check(
      fail.inventory.length === 5 &&
        same(
          fail.inventory,
          a.inventory.filter((x) => !report(x)),
        ) &&
        same(
          fail.hosts.files,
          a.hosts.files.filter((f) => f.service !== 'report-worker'),
        ) &&
        a.hosts.attempts.length === fail.hosts.attempts.length + 1 &&
        a.hosts.attempts.at(-1).service === 'report-worker',
      'only failed item re-executed, successful file receipts and ledger stable',
    )
  }
}

// Capture the rendered table independently of the JSON backing the page.
async function rendered(p, n) {
  const labels = { pending_verification:'待调测',pending_acceptance: '待验收', accepted: '已验收', failed: '失败', stopped: '已停止' }
  const body = await text()
  const out = { status: labels[p.status], rows: [] }
  check(!!out.status && body.includes(out.status), 'visible project status ' + out.status)
  if (n === 7) return out
  const data = await page.locator('tr[data-row-key]').evaluateAll((rows) =>
    rows.map((tr) => ({
      id: tr.dataset.rowKey,
      cells: [...tr.cells].map((c) => c.innerText.replace(/[\s\u200b]+/g, '')),
    })),
  )
  for (const it of p.plan) {
    const found = data.find((i) => i.id === it.id)
    const state =
      n === 6
        ? it.action === 'skip'
          ? '—'
          : '通过'
        : it.action === 'skip'
          ? '不变'
          : { succeeded: '成功', cancelled: '已取消', failed: '失败', unconfirmed: '待核对' }[it.executionStatus]
    const hasServiceAndTarget =
      (found?.cells.includes(it.serviceName) && found?.cells.includes(it.targetKey)) ||
      !!found?.cells.some((c) => c === it.serviceName + it.targetKey)
    const exact = !!found && hasServiceAndTarget && found.cells.includes(state)
    out.rows.push({
      id: it.id,
      service: it.serviceName,
      target: it.targetKey,
      expected: state,
      matched: exact,
      observed: found?.cells.slice(0, n === 6 ? 3 : 4).map(clean),
    })
  }
  check(
    out.rows.length > 0 && out.rows.every((r) => r.matched),
    'rendered status for each service and host in table',
  )
  return out
}

async function run() {
  cfg = await receive()
  base = cfg.url
  env = cfg.env
  ui = base + '/console/env/' + env + '/delivery/'
  api = base + '/api/v1/environments/' + env
  observe = require('./observations.cjs')({ cfg, query, check, readInventory, details, write, clean })
  await open()
  write('fixture.json', {
    mode,
    env,
    ids: cfg.ids,
    kits: cfg.kits,
    agentSha: cfg.agentSha,
    agents: cfg.agents,
    chrome: br.version(),
  })
  for (const [index, name] of selected.entries()) {
    phase = name
    const firstShot = screens.length,
      firstCheck = checks.length
    const n = index + 1
    log('begin', name, expected[name])
    const before = await observe.frame(n >= 6 ? project : '', name + '-before')
    const extra =
      mode === 'seven'
        ? await normal(n, before)
        : mode === 'stop'
          ? await stopCase()
          : mode === 'disconnect'
            ? await disconnectCase()
            : await retryCase()
    const after = await observe.frame(project, name + '-after')
    check(
      latest?.id === project &&
        latest?.status === after.project.status &&
        after.project.name &&
        (await text()).includes(after.project.name),
      'browser detail and live project name/status agree',
    )
    extra.ui = await rendered(after.project, n)
    extra.precheck = prechecks[project]
    const shots = screens.slice(firstShot)
    const diff = observe.compareFrames(name, before, after, expected[name], shots, extra)
    if (mode === 'seven') observe.stepChecks(n, before, after, diff)
    else negativeChecks(after, extra)
    const failed = checks
      .slice(firstCheck)
      .filter((c) => !c.ok)
      .map((c) => c.what)
    steps.push({
      name,
      expected: expected[name],
      status: failed.length ? 'FAIL' : 'PASS',
      projectId: project,
      executionRunId: after.project.executionRunId,
      verifyRunId: after.project.verifyRunId,
      actual: after.project.status,
      inventory: [before.inventory.length, after.inventory.length],
      changes: diff.length,
      screens: shots,
      failed,
    })
    write('steps.json', steps)
  }
}
async function finish(error) {
  if (!cfg) {
    process.exitCode = 1
    return
  }
  if (error) {
    const message = clean(error.stack || error.message).slice(0, 800)
    check(false, message)
    if (page && page.url().includes('/console/env/')) {
      await save('failure-' + phase).catch(() => {})
      if (project)
        await observe
          .frame(project, 'failure')
          .then((f) => write('partial.json', f))
          .catch(() => {})
    }
    if (selected.includes(phase))
      steps.push({
        name: phase,
        expected: expected[phase],
        status: 'FAIL',
        projectId: project,
        failed: [message],
      })
  }
  for (const name of selected)
    if (!steps.some((s) => s.name === name)) steps.push({ name, expected: expected[name], status: 'SKIP' })
  await br?.close()
  const skipped = steps.filter((s) => s.status === 'SKIP').length
  const failed = checks.filter((c) => !c.ok).length
  const browserExit = error || failed || skipped || errors ? 1 : 0
  write('steps.json', steps)
  write('requests.json', requests)
  write('checks.json', checks)
  write('result.json', {
    mode,
    passed: checks.length - failed,
    failed,
    skipped,
    pageErrors: errors,
    browserExit,
    sseCount: sse,
    sseEvents: seen,
    problems,
  })
  log('finish', mode, 'status', browserExit)
  process.exitCode = browserExit
}
run()
  .then(
    () => finish(),
    (e) => finish(e),
  )
  .catch(() => {
    process.exitCode = 1
  })
  .finally(() => {
    stream.close()
    process.stdin.destroy()
  })
