// Detector regression checks use an isolated, static browser page. They never
// modify the inspected application or fulfil its network requests.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright')
const assert = require('node:assert/strict')
const { layout, wording, classify } = require('./rules.cjs')
const measure = require('./measure.cjs')
const { maskLocatorsOf, screenshotWithMaskFallback } = require('./walk.cjs')
const names = []
function expect(ok, name) {
  assert.ok(ok, name)
  names.push(name)
}
async function main() {
  const extraArgs = (process.env.CHROME_ARGS || '').split(/\s+/).filter(Boolean)
  const browser = await chromium.launch({
    executablePath: process.env.CHROME_BIN,
    headless: true,
    args: ['--disable-dev-shm-usage', ...extraArgs],
  })
  try {
    const p = await browser.newPage({ viewport: { width: 1280, height: 720 } })
    await p.route('**/*', (route) => route.abort())
    const probeRaw = async (markup, css = '') => {
      await p.setContent(
        '<html lang="zh-CN"><style>*{box-sizing:border-box}body{margin:0}header{height:48px}nav{position:fixed;width:220px}main{position:fixed;inset:48px 0 0 220px;padding:16px;display:flex;overflow:auto}.card{flex:1;display:flex;min-height:0;overflow:hidden}.pane{overflow:auto;flex:1;min-width:0}' +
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
          '<div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13"><div style="height:960px">底座卡片滚动</div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation Panel fill allowed',
    )
    expect(
      (
        await probe(
          '<div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13 _withFooter_abc_18"><div class="_content_abc_19"><div style="height:900px">表单内容</div></div><div class="_footer_abc_21"><button>保存</button></div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation Panel withFooter allowed',
    )
    expect(
      (
        await probe(
          '<div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13"><div class="ant-splitter _split_abc_37"><div class="ant-splitter-panel _pane_abc_38"><div style="height:920px">左侧</div></div><div class="ant-splitter-panel _pane_abc_38"><div style="height:960px">右侧</div></div></div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation SplitPanel parallel panes allowed',
    )
    expect(
      (
        await probe(
          '<div class="ant-flex _row_abc_30"><div class="ant-flex _column_abc_33"><div class="ant-card _panel_abc_3 _auto_abc_6" style="height:160px"><div class="ant-card-body _body_abc_13">上卡</div></div><div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13">下卡</div></div></div><div class="ant-card _panel_abc_3 _fill_abc_5" style="flex:1"><div class="ant-card-body _body_abc_13">右卡</div></div></div>',
          foundationCss,
        )
      ).length === 0,
      'foundation PanelRow aligned columns allowed',
    )
    expect(
      (
        await probe(
          '<div class="ant-card _panel_abc_3 _plain_abc_4 _fill_abc_5"><div class="ant-card-body _body_abc_13">无外框卡片</div></div>',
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
          '<div class="ant-card _panel_abc_3 _auto_abc_6" style="height:370px"><div class="ant-card-body _body_abc_13">短卡片</div></div>',
          foundationCss,
        )
      ).includes('cardBottom'),
      'short foundation Panel fails cardBottom',
    )
    expect(
      (
        await probe(
          '<div class="ant-card _panel_abc_3 _fill_abc_5" style="min-height:0;height:0;flex:none"><div class="ant-card-body _body_abc_13">零高面板</div></div>',
          foundationCss,
        )
      ).includes('collapsed'),
      'collapsed foundation Panel fails collapsed',
    )
    expect(
      (
        await probe(
          '<div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13"><div class="ant-splitter _split_abc_37"><div class="ant-splitter-panel _pane_abc_38">左</div><div class="ant-splitter-panel _pane_abc_38" style="height:0;flex:none">右</div></div></div></div>',
          foundationCss,
        )
      ).includes('collapsed'),
      'collapsed foundation SplitPanel pane fails collapsed',
    )
    expect(
      (
        await probe(
          '<div class="ant-flex _row_abc_30"><div class="ant-flex _column_abc_33"><div class="ant-card _panel_abc_3 _auto_abc_6" style="height:260px"><div class="ant-card-body _body_abc_13">左短卡</div></div></div><div class="ant-card _panel_abc_3 _fill_abc_5" style="flex:1"><div class="ant-card-body _body_abc_13">右满卡</div></div></div>',
          foundationCss,
        )
      ).includes('columnBottom'),
      'unaligned foundation PanelRow fails columnBottom',
    )
    const clippedPanel = await probeRaw(
      '<div class="ant-card _panel_abc_3 _fill_abc_5"><div class="ant-card-body _body_abc_13 _withFooter_abc_18"><div style="flex:none;height:900px">过长内容</div><div class="_footer_abc_21"><button>保存</button></div></div></div>',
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
      !wording(['Go Agent 支持 HTTP 和 PostgreSQL', '阈值 20 MiB', '2026-01-02 10:00:03']).hits.length,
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
