#!/usr/bin/env node
/**
 * Chrome 88 内核兼容检查（在 npm run build 之后运行）。
 *
 * 1. JS：用 es-check 按 browserslist（chrome >= 87）检查语法和 API。
 *    core-js 能垫的 API 会由 @vitejs/plugin-legacy 的 modernPolyfills 注入，所以忽略。
 *    另外忽略两项已确认无害的误报：
 *      - ErrorCause：new Error(msg, { cause }) 在旧内核里第二个参数会被忽略，不报错
 *      - ArrayPrototypeGroup：cmdk 内部对象自己的 group() 方法，不是 Array.prototype.group
 * 2. CSS：扫描产物里 Chrome 88 不支持的写法。
 * 3. 确认 polyfills 已注入到 index.html。
 */
import { execFileSync } from 'node:child_process'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { join, relative } from 'node:path'

const dir = process.argv[2] || 'dist'
const assets = join(dir, 'assets')
if (!existsSync(assets)) {
  console.error(`找不到 ${assets}，请先运行 npm run build`)
  process.exit(1)
}

let failed = false
const fail = (msg) => {
  failed = true
  console.error(`✗ ${msg}`)
}

// 1. JS。es-check 只认相对路径
const glob = './' + relative('.', assets)
try {
  execFileSync(
    process.platform === 'win32' ? 'npx.cmd' : 'npx',
    [
      'es-check',
      'checkBrowser',
      `${glob}/*.js`,
      '--module',
      '--checkFeatures',
      '--ignorePolyfillable=core-js',
      '--ignore=ErrorCause,ArrayPrototypeGroup',
      `--not=${glob}/polyfills`,
      '--browserslistQuery=chrome >= 87',
      '--quiet',
    ],
    { stdio: 'inherit' },
  )
  console.log('✓ JS 语法和 API 符合 Chrome 87+（可垫的 API 由 polyfills 提供）')
} catch {
  fail('JS 检查未通过，见上方 es-check 输出')
}

// 2. CSS
const cssRules = [
  [/oklch\(|oklab\(|lab\(|lch\(/, 'oklch/lab 颜色（Chrome 111+）'],
  [/color-mix\(/, 'color-mix()（Chrome 111+）'],
  [/:has\(/, ':has()（Chrome 105+）'],
  [/@container/, '@container 容器查询（Chrome 105+）'],
  [/@layer/, '原生 @layer（Chrome 99+）'],
  [/\d(dvh|svh|lvh|dvw|svw|lvw)\b/, '动态视口单位 dvh/svh（Chrome 108+）'],
  [/overflow(-[xy])?:\s*clip/, 'overflow: clip（Chrome 90+）'],
  [/text-wrap:\s*(balance|pretty)/, 'text-wrap（Chrome 114+，不支持时只是不生效）', true],
  [/(^|[;{])\s*(translate|rotate|scale):/, '独立变换属性 translate/rotate/scale（Chrome 104+）'],
  [/&[.:\[ ]/, '原生 CSS 嵌套（Chrome 112+）'],
]
for (const f of readdirSync(assets).filter((n) => n.endsWith('.css'))) {
  const css = readFileSync(join(assets, f), 'utf8')
  for (const [re, label, warnOnly] of cssRules) {
    if (re.test(css)) {
      if (warnOnly) console.warn(`! ${f} 使用了 ${label}`)
      else fail(`${f} 使用了 ${label}`)
    }
  }
}
if (!failed) console.log('✓ CSS 没有 Chrome 88 不支持的写法')

// 3. polyfills 注入
const html = readFileSync(join(dir, 'index.html'), 'utf8')
if (/polyfills-[\w-]+\.js/.test(html)) console.log('✓ index.html 已引入 polyfills')
else fail('index.html 没有引入 polyfills，检查 vite.config.ts 里的 legacy 插件')

process.exit(failed ? 1 : 0)
