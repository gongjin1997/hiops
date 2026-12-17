// Detector regression checks use an isolated, static browser page. They never
// modify the inspected application or fulfil its network requests.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright')
const assert = require('node:assert/strict')
const { layout, wording, classify } = require('./rules.cjs')
const measure = require('./measure.cjs')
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
    const probe = async (markup, css = '') => {
      await p.setContent(
        '<html lang="zh-CN"><style>*{box-sizing:border-box}body{margin:0}header{height:48px}nav{position:fixed;width:220px}main{position:fixed;inset:48px 0 0 220px;padding:16px;display:flex;overflow:auto}.card{flex:1;display:flex;min-height:0;overflow:hidden}.pane{overflow:auto;flex:1;min-width:0}' +
          css +
          '</style><header>标题</header><nav aria-label="主导航">分组</nav><main>' +
          markup +
          '</main></html>',
      )
      return layout(await p.evaluate(measure))
    }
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
    console.log(JSON.stringify({ passed: names.length, tests: names }))
  } finally {
    await browser.close()
  }
}
main().catch((e) => {
  console.error(e.message)
  process.exitCode = 1
})
