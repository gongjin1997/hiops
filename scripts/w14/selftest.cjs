// Detector regression checks use an isolated, static browser page. They never
// modify the inspected application or fulfil its network requests.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright')
const assert = require('node:assert/strict')
const { layout, wording, classify } = require('./rules.cjs')
const measure = require('./measure.cjs')
const { maskLocatorsOf, screenshotWithMaskFallback, monitor } = require('./walk.cjs')
const http = require('node:http')
const names = []
function expect(ok, name) {
  assert.ok(ok, name)
  names.push(name)
}
// Exercise the real request/response events on a disposable loopback server.
async function checkMonitorClose(browser) {
  const server = http.createServer((req, res) => {
    if (req.url === '/api/v1/stalled') return
    if (req.url === '/api/v1/partial') {
      res.writeHead(200, { 'Content-Type': 'text/plain' })
      res.write('partial')
      return
    }
    if (req.url === '/api/v1/me') return setTimeout(() => res.end('ok'), 220)
    if (req.url === '/api/v1/error') return setTimeout(() => res.writeHead(503).end(), 60)
    res.writeHead(200, { 'Content-Type': 'text/html' }).end('<main>ready</main>')
  })
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  const base = 'http://127.0.0.1:' + server.address().port
  const fields = () => ({ requests: [], actions: [], console: [], pageErrors: [] })
  try {
    for (const stalled of [false, true]) {
      const page = await browser.newPage()
      try {
        await page.goto(base)
        const initial = fields()
        const last = fields()
        const m = monitor(page, initial, undefined, { base, profiles: [] })
        const start = async (name) => {
          const url = base + '/api/v1/' + name
          await Promise.all([
            page.waitForRequest(url, { timeout: 3000 }),
            page.evaluate((url) => {
              void fetch(url).then((r) => r.text())
            }, url),
          ])
        }
        await start(stalled ? 'stalled' : 'me')
        m.set(last)
        await start(stalled ? 'partial' : 'me')
        m.set(initial)
        if (!stalled) await start('error')
        const before = Date.now()
        await m.close(stalled ? 600 : 2500)
        if (stalled) {
          expect(Date.now() - before < 4000 && page.isClosed(), 'monitor close is bounded')
          expect(
            initial.requests[0].status === null && classify(initial).includes('noResponse'),
            'no headers before close still fails',
          )
          expect(
            last.requests[0].status === 200 && classify(last).includes('notSettled'),
            'unfinished response body still fails on original row',
          )
        } else {
          expect(
            initial.requests[0].status === 200 && initial.requests[0].ms > 0,
            'bootstrap response received after row switch',
          )
          expect(
            last.requests[0].status === 200 && last.requests[0].ms > 0 && !classify(last).length,
            'last page request finishes before close',
          )
          expect(
            initial.requests[1].status === 503 && classify(initial).includes('http5xx'),
            'late HTTP error still fails',
          )
        }
      } finally {
        if (!page.isClosed()) await page.close()
      }
    }
  } finally {
    server.close()
    server.closeAllConnections()
  }
}
async function main() {
  const extraArgs = (process.env.CHROME_ARGS || '').split(/\s+/).filter(Boolean)
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN,
    headless: true,
    args: ['--disable-dev-shm-usage', ...extraArgs],
  })
  try {
    await checkMonitorClose(browser)
    const p = await browser.newPage({ viewport: { width: 1280, height: 720 } })
    await p.route('**/*', (route) => route.abort())
    const probeRaw = async (markup, css = '') => {
      await p.setContent(
        '<html lang="zh-CN"><style>*{box-sizing:border-box}body{margin:0}header{height:56px}nav{position:fixed;width:240px}main{position:fixed;inset:56px 0 0 240px;padding:16px;display:flex;overflow:auto}.card{flex:1;display:flex;min-height:0;overflow:hidden}.pane{overflow:auto;flex:1;min-width:0}' +
          css +
          '</style><header>标题</header><nav aria-label="主导航">分组</nav><main>' +
          markup +
          '</main></html>',
      )
      return p.evaluate(measure)
    }
    const foundationCss =
      'main{flex-direction:column;gap:16px}._panel_abc_3{min-width:0}._fill_abc_5{flex:1 1 0;min-height:240px;display:flex;flex-direction:column}._auto_abc_6{flex:none}._body_abc_13{min-width:0}._fill_abc_5>._body_abc_13{flex:1 1 0;min-height:0;overflow:auto}._fill_abc_5>._withFooter_abc_18{display:flex;flex-direction:column;overflow:hidden}._content_abc_19{flex:1 1 0;min-height:0;overflow:auto}._footer_abc_21{flex:none;height:56px}._row_abc_30{display:flex;gap:16px;flex:1 1 0;min-height:0}._column_abc_33{display:flex;flex-direction:column;gap:16px;flex:1 1 0;min-width:0;min-height:0}._split_abc_37{display:flex;height:100%}._pane_abc_38{flex:1;min-height:0;overflow:auto;display:flex;flex-direction:column}'
    const probe = async (markup, css = '') => layout(await probeRaw(markup, css))
    expect(
      (
        await probe(
          '<section class="card split"><div class="pane"><div style="height:920px">左侧滚动</div></div><div class="pane"><div style="height:960px">右侧滚动</div></div></section>',
        )
      ).length === 0,
      'parallel scroll regions allowed',
    )
    expect(
      (await probe('<section class="card fill"><p>尚无配置文件</p></section>')).length === 0,
      'real empty state',
    )
    expect(
      (await probe('<section class="card fill"><p>折叠后文字</p></section>', '.card{height:0}')).includes(
        'collapsed',
      ),
      'zero card with text',
    )
    expect(
      (
        await probe(
          '<section class="card split"><div class="pane">左</div><div class="pane" style="height:0">有字</div></section>',
        )
      ).includes('collapsed'),
      'zero pane next to visible pane',
    )
    expect((await probe('<section class="card fill"></section>')).includes('blank'), 'blank')
    expect(
      (await probe('<section class="card fill"><span style="opacity:0">隐身内容</span></section>')).includes(
        'blank',
      ),
      'hidden content',
    )
    expect(
      (
        await probe(
          '<section class="card fill"><div class="pane"><div style="width:2400px">长表格</div></div></section>',
        )
      ).includes('horizontal'),
      'horizontal',
    )
    expect(
      (
        await probe(
          '<section class="card fill"><div class="pane"><div style="height:1000px"><div style="height:200px;overflow:auto"><div style="height:600px">套叠</div></div></div></div></section>',
        )
      ).includes('doubleScroll'),
      'nested vertical',
    )
    expect(
      (await probe('<section class="card fill">主卡片</section>', '.card{height:370px}')).includes(
        'cardBottom',
      ),
      'bottom gap',
    )
    expect(
      (
        await probe(
          '<section class="card split"><div class="pane">侧栏</div><div style="height:1200px"><p style="height:900px">表单</p><button>保存</button></div></section>',
        )
      ).includes('clipped'),
      'clipped form action',
    )
    expect(
      !(
        await probe(
          '<div class="scroll" style="height:640px; overflow:auto;flex:1"><section class="card" style="height:1200px">报告</section></div>',
        )
      ).includes('cardBottom'),
      'report scroll container owns bottom',
    )
    // Foundation Panel positive & negative layout checks
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13"><div style="height:960px">底座卡片滚动</div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation Panel fill allowed',
    )
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13 _withFooter_abc_18"><div class="_content_abc_19"><div style="height:900px">表单内容</div></div><div class="_footer_abc_21"><button>保存</button></div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation Panel withFooter allowed',
    )
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13"><div class="_split_abc_37"><div data-split-pane="side" class="_pane_abc_38"><div style="height:920px">左侧</div></div><div data-split-pane="side" class="_pane_abc_38"><div style="height:960px">右侧</div></div></div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation SplitPanel parallel panes allowed',
    )
    expect(
      (
        await probe(
          '<div data-panel-row="fill" class="_row_abc_30"><div data-panel-column="" class="_column_abc_33"><div data-panel="card" class="_panel_abc_3 _auto_abc_6" style="height:160px"><div data-panel-body="" class="_body_abc_13">上卡</div></div><div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13">下卡</div></div></div><div data-panel="card" class="_panel_abc_3 _fill_abc_5" style="flex:1"><div data-panel-body="" class="_body_abc_13">右卡</div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation PanelRow aligned columns allowed',
    )
    expect(
      (
        await probe(
          '<div data-panel="plain" class="_panel_abc_3 _plain_abc_4 _fill_abc_5"><div data-panel-body="" class="_body_abc_13">无外框卡片</div></div>',
          foundationCss,
        )
      ).includes('cardMissing'),
      'plain Panel alone fails cardMissing',
    )
    expect(
      (await probe('<div>裸容器内容</div>', foundationCss)).includes('cardMissing'),
      'missing Panel fails cardMissing',
    )
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _auto_abc_6" style="height:370px"><div data-panel-body="" class="_body_abc_13">短卡片</div></div>',
          foundationCss,
        )
      ).includes('cardBottom'),
      'short foundation Panel fails cardBottom',
    )
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _fill_abc_5" style="min-height:0;height:0;flex:none"><div data-panel-body="" class="_body_abc_13">零高面板</div></div>',
          foundationCss,
        )
      ).includes('collapsed'),
      'collapsed foundation Panel fails collapsed',
    )
    expect(
      (
        await probe(
          '<div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13"><div class="_split_abc_37"><div data-split-pane="side" class="_pane_abc_38">左</div><div data-split-pane="side" class="_pane_abc_38" style="height:0;flex:none">右</div></div></div></div>',
          foundationCss,
        )
      ).includes('collapsed'),
      'collapsed foundation SplitPanel pane fails collapsed',
    )
    expect(
      (
        await probe(
          '<div data-panel-row="fill" class="_row_abc_30"><div data-panel-column="" class="_column_abc_33"><div data-panel="card" class="_panel_abc_3 _auto_abc_6" style="height:260px"><div data-panel-body="" class="_body_abc_13">左短卡</div></div></div><div data-panel="card" class="_panel_abc_3 _fill_abc_5" style="flex:1"><div data-panel-body="" class="_body_abc_13">右满卡</div></div></div>',
          foundationCss,
        )
      ).includes('columnBottom'),
      'unaligned foundation PanelRow fails columnBottom',
    )
    const clippedPanel = await probeRaw(
      '<div data-panel="card" class="_panel_abc_3 _fill_abc_5"><div data-panel-body="" class="_body_abc_13 _withFooter_abc_18"><div style="flex:none;height:900px">过长内容</div><div class="_footer_abc_21"><button>保存</button></div></div></div>',
      foundationCss,
    )
    expect(
      layout(clippedPanel).includes('clipped') && clippedPanel.occluded.some((x) => x.action === '保存'),
      'clipped foundation Panel body catches occluded action',
    )
    expect(!wording(['例如 /var/log/app/error.log'], 'ops.collect').hits.length, 'file example')
    expect(
      wording(['例如 /var/log/app/error.log Permission denied'], 'ops.collect').hits.some(
        (x) => x.type === 'englishMessage',
      ),
      'error after valid filename',
    )
    expect(
      wording(['auth.login'], 'system.oplogs').hits.some((x) => x.type === 'internalCode'),
      'action code',
    )
    expect(
      wording(['console'], 'system.menus').hits.some((x) => x.type === 'englishWord'),
      'standalone menu code',
    )
    expect(!wording(['/console/env/{env}/home'], 'system.menus').hits.length, 'menu path field')
    expect(!wording(['/var/log/app/error.log'], 'ops.collect').hits.length, 'collect placeholder')
    expect(!wording(['/opt/hiops/files/app/error.log'], 'ops.collect').hits.length, 'collect hiops placeholder')
    expect(
      wording(['/opt/hiops/files/app/error.log error: forbidden'], 'ops.collect').hits.some(
        (x) => x.type === 'englishMessage',
      ),
      'suffix after hiops path',
    )
    expect(!wording(['/etc/app/config.ini'], 'ops.dispatch').hits.length, 'dispatch placeholder')
    expect(
      wording(['/var/log/app/error.log error: forbidden'], 'ops.collect').hits.some(
        (x) => x.type === 'englishMessage',
      ),
      'suffix after a path',
    )
    expect(
      wording(['GET /api/v1/environments/{project}/hosts'], 'observe.metrics').hits.some(
        (x) => x.token === 'environments',
      ),
      'route identifiers on metrics',
    )
    expect(
      wording(['Base Image'], 'delivery.rules').hits.some((x) => x.type === 'englishWord'),
      'English built-in name',
    )
    expect(
      wording(['filePermission'], 'config.dictionaries').hits.some((x) => x.type === 'internalCode'),
      'raw dictionary field',
    )
    // Structured DOM-slot calibration: positive & negative controls on real browser DOM
    const probeWording = async (markup, key) => {
      const raw = await probeRaw(markup)
      return wording([raw.text], key, raw.slots)
    }
    // 1. assets.models 编码 column (positive, wrong column, multiset duplicate, suffix error, split AntD table)
    expect(
      !(
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>模型名称</th><th>编码</th><th>分组</th></tr></thead><tbody><tr><td>主机</td><td>m_host</td><td>主机管理</td></tr><tr><td>安全域</td><td>m_security_area</td><td>组织架构</td></tr></tbody></table></section>',
          'assets.models',
        )
      ).hits.length,
      'assets.models code column allowed',
    )
    expect(
      !(
        await probeWording(
          '<section class="card fill"><div data-table-frame="panel"><div data-table-scroll="" style="overflow:auto"><table><colgroup><col><col></colgroup><thead><tr><th>模型名称</th><th>编码</th></tr></thead><tbody><tr><td>主机</td><td>m_host</td></tr></tbody></table></div></div></section>',
          'assets.models',
        )
      ).hits.length,
      'assets.models kit table code column allowed',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>模型名称</th><th>编码</th></tr></thead><tbody><tr><td>m_host</td><td>m_region</td></tr></tbody></table></section>',
          'assets.models',
        )
      ).hits.some((x) => x.type === 'internalCode' && x.token === 'm_host'),
      'assets.models code in name column fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>模型名称</th><th>编码</th></tr></thead><tbody><tr><td>m_host</td><td>m_host</td></tr></tbody></table></section>',
          'assets.models',
        )
      ).hits.some((x) => x.type === 'internalCode' && x.token === 'm_host'),
      'assets.models duplicate code outside code column fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>模型名称</th><th>编码</th></tr></thead><tbody><tr><td>主机</td><td>m_host error</td></tr></tbody></table></section>',
          'assets.models',
        )
      ).hits.some((x) => x.type === 'englishMessage'),
      'assets.models code column with trailing error fails',
    )
    expect(
      wording(['m_host'], 'assets.models').hits.some((x) => x.type === 'internalCode'),
      'assets.models plain code without DOM slot fails',
    )
    // 2. config.dictionaries SideList .hint paired with CJK .label
    expect(
      !(
        await probeWording(
          '<section class="card fill"><ul><li><button type="button"><span><span data-side-label="" style="display:block">文件权限编码</span><span data-side-hint="" style="display:block">filePermission</span></span></button></li><li><button type="button"><span><span data-side-label="" style="display:block">任务</span><span data-side-hint="" style="display:block">task</span></span></button></li></ul></section>',
          'config.dictionaries',
        )
      ).hits.length,
      'config.dictionaries sidelist hint paired with CJK label allowed',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><ul><li><button type="button"><span><span data-side-label="" style="display:block">File Permission</span><span data-side-hint="" style="display:block">filePermission</span></span></button></li></ul></section>',
          'config.dictionaries',
        )
      ).hits.some((x) => x.type === 'internalCode' && x.token === 'filePermission'),
      'config.dictionaries untranslated label does not exempt hint',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>编码</th><th>内容</th></tr></thead><tbody><tr><td>filePermission</td><td>只读</td></tr></tbody></table></section>',
          'config.dictionaries',
        )
      ).hits.some((x) => x.type === 'internalCode' && x.token === 'filePermission'),
      'config.dictionaries code in right table still fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><ul><li><button type="button"><span><span data-side-label="" style="display:block">文件权限编码</span><span data-side-hint="" style="display:block">filePermission failed</span></span></button></li></ul></section>',
          'config.dictionaries',
        )
      ).hits.some((x) => x.token === 'failed'),
      'config.dictionaries hint with extra english fails',
    )
    // 3. delivery.rules {var} path-rule columns vs 规则名称
    expect(
      !(
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>规则名称</th><th>对象存储路径规则</th><th>镜像仓库路径规则</th></tr></thead><tbody><tr><td>基础镜像</td><td>{deploy_version}/backend/deployment/runtimes/</td><td>{repo}/{orga}/{image_name}:{image_version}</td></tr><tr><td>交付清单</td><td>{deploy_version}/backend/deployment/{deploy_version}.json</td><td>—</td></tr></tbody></table></section>',
          'delivery.rules',
        )
      ).hits.length,
      'delivery.rules path template columns allowed',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>规则名称</th><th>对象存储路径规则</th></tr></thead><tbody><tr><td>基础镜像 Base Image</td><td>{deploy_version}/images/{service_name}/</td></tr></tbody></table></section>',
          'delivery.rules',
        )
      ).hits.some((x) => x.type === 'englishWord' && x.token === 'Base'),
      'delivery.rules English built-in name still fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>规则名称</th><th>对象存储路径规则</th></tr></thead><tbody><tr><td>{deploy_version}/images/{service_name}/</td><td>—</td></tr></tbody></table></section>',
          'delivery.rules',
        )
      ).hits.some((x) => x.type === 'internalCode' && x.token === 'deploy_version'),
      'delivery.rules path template in name column fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>规则名称</th><th>对象存储路径规则</th></tr></thead><tbody><tr><td>镜像</td><td>{deploy_version}/images/ error</td></tr></tbody></table></section>',
          'delivery.rules',
        )
      ).hits.some((x) => x.type === 'englishMessage'),
      'delivery.rules path column with trailing error fails',
    )
    // 4. ops.collect documented inline directory paths & 以 root 运行
    expect(
      !wording(
        [
          '每台主机收集一个文件。节点程序用自己的运行账号读文件，以 root 运行时所有文件都能读。提交前会核对目录授权和节点能力。',
          '限 /opt/hiops/files/ 下的单个文件。要收 /var/log、/etc 等其他目录的文件，先在“收集目录”里登记该目录。平台与节点协商启用流式传输后最大 1 GiB，旧版或未协商时最大 8 MiB。',
        ],
        'ops.collect',
      ).hits.length,
      'ops.collect documented inline paths and root note allowed',
    )
    expect(
      wording(
        ['节点程序用自己的运行账号读文件，以 root 运行时 Permission denied'],
        'ops.collect',
      ).hits.some((x) => x.type === 'englishMessage'),
      'ops.collect error after root note still fails',
    )
    expect(
      wording(['限 /opt/hiops/files/secret.txt 下的文件'], 'ops.collect').hits.some(
        (x) => x.type === 'internalCode' && x.token === 'secret.txt',
      ),
      'ops.collect undocumented file path still fails',
    )
    expect(
      wording(['以 root 运行时所有文件都能读'], 'overview').hits.some(
        (x) => x.type === 'englishWord' && x.token === 'root',
      ),
      'root phrase on non-collect page fails',
    )
    expect(
      wording(['当前用户 root'], 'ops.collect').hits.some(
        (x) => x.type === 'englishWord' && x.token === 'root',
      ),
      'standalone root word on ops.collect fails',
    )
    // 5. system.oplogs & audit shortened 8-hex IDs: letter-prefixed AND digit-prefixed in the SAME dataset.
    // Calibrated ONLY for formatted 对象 cells; 主体 column with raw/shortened hex MUST FAIL for BOTH prefixes.
    const auditPositiveMarkup =
      '<section class="card fill"><table><thead><tr><th>时间</th><th>主体</th><th>动作</th><th>对象</th><th>结果</th></tr></thead><tbody>' +
      '<tr><td>2026-12-18 09:01:29</td><td>巡检只读成员</td><td>登录平台</td><td>账号会话 · af4f708e…</td><td>成功</td></tr>' +
      '<tr><td>2026-12-18 09:01:29</td><td>平台管理员</td><td>修改密码</td><td>登录凭据 · 289f03cb…</td><td>成功</td></tr>' +
      '<tr><td>2026-12-18 09:01:28</td><td>平台管理员</td><td>节点 Salt 巡检</td><td>Salt 节点 · c0ffee12…</td><td>成功</td></tr>' +
      '</tbody></table></section>'
    expect(
      !(await probeWording(auditPositiveMarkup, 'system.oplogs')).hits.length,
      'system.oplogs object column allows both letter-prefixed and digit-prefixed 8-hex IDs',
    )
    expect(
      !(await probeWording(auditPositiveMarkup, 'audit')).hits.length,
      'audit object column allows both letter-prefixed and digit-prefixed 8-hex IDs',
    )
    const actorShortHexRes = await probeWording(
      '<section class="card fill"><table><thead><tr><th>时间</th><th>主体</th><th>动作</th><th>对象</th></tr></thead><tbody>' +
        '<tr><td>2026-12-18 09:01:29</td><td>af4f708e…</td><td>修改密码</td><td>登录凭据 · af4f708e…</td></tr>' +
        '<tr><td>2026-12-18 09:01:28</td><td>289f03cb…</td><td>修改密码</td><td>登录凭据 · 289f03cb…</td></tr>' +
        '</tbody></table></section>',
      'system.oplogs',
    )
    expect(
      actorShortHexRes.hits.some((x) => x.type === 'idShort' && x.token === 'af4f708e…') &&
        actorShortHexRes.hits.some((x) => x.type === 'idShort' && x.token === '289f03cb…'),
      'system.oplogs actor column rejects both letter-prefixed and digit-prefixed 8-hex IDs',
    )
    const auditFull32Res = await probeWording(
      '<section class="card fill"><table><thead><tr><th>主体</th><th>对象</th></tr></thead><tbody>' +
        '<tr><td>巡检只读成员</td><td>用户 · af4f708e1234567890abcdef12345678</td></tr>' +
        '<tr><td>平台管理员</td><td>用户 · 289f03cb1234567890abcdef12345678</td></tr>' +
        '</tbody></table></section>',
      'system.oplogs',
    )
    expect(
      auditFull32Res.hits.some((x) => x.type === 'id32' && x.token === 'af4f708e1234567890abcdef12345678') &&
        auditFull32Res.hits.some((x) => x.type === 'id32' && x.token === '289f03cb1234567890abcdef12345678'),
      'system.oplogs full 32-hex ID in object column still fails id32',
    )
    const auditWrongColRes = await probeWording(
      '<section class="card fill"><table><thead><tr><th>主体</th><th>动作</th><th>对象</th></tr></thead><tbody>' +
        '<tr><td>巡检只读成员</td><td>登录凭据 · af4f708e…</td><td>用户 · af4f708e…</td></tr>' +
        '<tr><td>平台管理员</td><td>登录凭据 · 289f03cb…</td><td>用户 · 289f03cb…</td></tr>' +
        '</tbody></table></section>',
      'system.oplogs',
    )
    expect(
      auditWrongColRes.hits.some((x) => x.type === 'idShort' && x.token === 'af4f708e…') &&
        auditWrongColRes.hits.some((x) => x.type === 'idShort' && x.token === '289f03cb…'),
      'system.oplogs shortened 8-hex ID in non-object column fails for both prefixes',
    )
    const auditExtraEnglishRes = await probeWording(
      '<section class="card fill"><table><thead><tr><th>主体</th><th>对象</th></tr></thead><tbody>' +
        '<tr><td>巡检只读成员</td><td>用户 · af4f708e… error</td></tr>' +
        '<tr><td>平台管理员</td><td>用户 · 289f03cb… failed</td></tr>' +
        '<tr><td>平台管理员</td><td>credential · af4f708e…</td></tr>' +
        '</tbody></table></section>',
      'system.oplogs',
    )
    expect(
      auditExtraEnglishRes.hits.some((x) => x.type === 'englishMessage' && x.token === 'error') &&
        auditExtraEnglishRes.hits.some((x) => x.type === 'englishWord' && x.token === 'failed') &&
        auditExtraEnglishRes.hits.some((x) => x.type === 'englishWord' && x.token === 'credential'),
      'system.oplogs same-line extra English or untranslated resource type fails',
    )
    expect(
      (
        await probeWording(
          '<section class="card fill"><table><thead><tr><th>主体</th><th>动作</th><th>对象</th></tr></thead><tbody>' +
            '<tr><td>巡检只读成员</td><td>用户 · af4f708e…</td><td>用户 · af4f708e…</td></tr>' +
            '</tbody></table></section>',
          'system.oplogs',
        )
      ).hits.some((x) => x.type === 'idShort' && x.token === 'af4f708e…'),
      'system.oplogs multiset duplicate outside object column still fails',
    )
    for (const [text, type] of [
      ['没有权限访问此页面', 'permission'],
      ['读取失败', 'errorText'],
      ['操作未完成', 'errorText'],
      ['default', 'internalCode'],
      ['env_settings', 'internalCode'],
      ['config.item:read', 'internalCode'],
      ['Bad Gateway', 'englishWord'],
      ['Permission denied', 'englishMessage'],
      ['P5-22', 'development'],
      ['暂未接入', 'development'],
      ['待后端', 'development'],
      ['2026-01-02T10:00:03Z', 'isoTime'],
      ['ab'.repeat(16), 'id32'],
      ['审批中心', 'retired'],
    ]) {
      expect(
        wording([text]).hits.some((x) => x.type === type),
        text,
      )
    }
    expect(
      !wording(['hiops-agent 支持 HTTP 和 PostgreSQL', '阈值 20 MiB', '2026-01-02 10:00:03']).hits.length,
      'valid terms',
    )
    for (const [row, type] of [
      [{ requests: [{ status: 401 }] }, 'permission'],
      [{ requests: [{ status: 403 }] }, 'permission'],
      [{ requests: [{ status: null }] }, 'noResponse'],
      [{ requests: [{ status: 200, wrongEnvironment: true }] }, 'environment'],
      [{ requests: [{ status: 404 }] }, 'http4xx'],
      [{ requests: [{ status: 503 }] }, 'http5xx'],
      [{ pageErrors: ['x'] }, 'pageError'],
      [{ requests: [{ failed: true }] }, 'network'],
    ]) {
      expect(classify(row).includes(type), type)
    }
    await p.setContent(
      '<html lang="zh-CN"><body><label>密钥<input type="password" value="demo-secret" style="width:160px;height:32px"></label><div>postgres://demo:pw@127.0.0.1:5432/db</div></body></html>',
    )
    const shot = await screenshotWithMaskFallback(
      p,
      { type: 'jpeg', quality: 82, animations: 'disabled', timeout: 6000 },
      maskLocatorsOf(p),
    )
    expect(Buffer.isBuffer(shot) && shot.length > 100 && shot[0] === 0xff && shot[1] === 0xd8, 'masked screenshot succeeds')
    expect((await p.locator('[data-w14-mask="1"]').count()) === 0, 'masked screenshot cleans overlays')
    let fallbackSawMask = 0
    const fakePage = {
      evaluate: p.evaluate.bind(p),
      screenshot: async (opts) => {
        if (opts && opts.mask) {
          throw new TypeError('Cannot add property 0, object is not extensible at new Highlight')
        }
        fallbackSawMask = await p.locator('[data-w14-mask="1"]').count()
        return p.screenshot(opts)
      },
    }
    const fallbackShot = await screenshotWithMaskFallback(
      fakePage,
      { type: 'jpeg', quality: 82, animations: 'disabled', timeout: 6000 },
      maskLocatorsOf(p),
    )
    expect(
      fallbackSawMask === 2 && Buffer.isBuffer(fallbackShot) && fallbackShot[0] === 0xff && fallbackShot[1] === 0xd8,
      'chromium92 highlight fallback masks password and dsn',
    )
    expect((await p.locator('[data-w14-mask="1"]').count()) === 0, 'chromium92 highlight fallback cleans overlays')
    let rethrown = false
    try {
      await screenshotWithMaskFallback(
        {
          evaluate: p.evaluate.bind(p),
          screenshot: async () => {
            throw new Error('unrelated screenshot failure')
          },
        },
        { type: 'jpeg', quality: 82 },
        maskLocatorsOf(p),
      )
    } catch (e) {
      rethrown = String(e.message) === 'unrelated screenshot failure'
    }
    expect(rethrown, 'unrelated screenshot errors are not swallowed')
    console.log(JSON.stringify({ passed: names.length, tests: names }))
  } finally {
    await browser.close()
  }
}
main().catch((e) => {
  console.error(e.message)
  process.exitCode = 1
})
