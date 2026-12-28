#!/usr/bin/env node
/**
 * 设计规则检查：把容易回潮的几条写成脚本，npm run lint 时一起跑。
 *   1. 不写零散字号：text-[13px] 这类一律用 tailwind.config.ts 里的字号阶梯
 *   2. 不写死颜色：#rrggbb、rgb()、hsl(数字) 只允许出现在白名单文件里（终端配色、取色器、颜色工具）
 *   3. 橙色（primary）只给主按钮、标志和加载进度：业务页面里不用 tone="primary" 的标签、状态点、进度条
 *   4. 分类色（--hue-*）只由 KindIcon、KindName、KindTag 用：业务页面里不出现，免得同一类对象在两页颜色不一样
 * 有意例外时在那一行末尾写 // design-ok: 原因
 */
import fs from 'node:fs'
import path from 'node:path'

const root = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..')
const files = []
const walk = (d) => {
  for (const f of fs.readdirSync(d, { withFileTypes: true })) {
    const p = path.join(d, f.name)
    if (f.isDirectory()) {
      if (!['test', 'testing', 'node_modules'].includes(f.name)) walk(p)
    } else if (/\.(tsx?|css)$/.test(f.name) && !/\.test\./.test(f.name)) files.push(p)
  }
}
walk(path.join(root, 'src'))

const colorAllow = [
  'src/domain/Log/colors.ts',

  'src/lib/palette.ts',
  'src/lib/theme.ts',
  'src/styles/',
  // 登录页的画布动画，颜色跟着场景走
  'src/modules/auth/stage/scene.ts',
]

const problems = []
for (const file of files) {
  const rel = path.relative(root, file).split(path.sep).join('/')
  const lines = fs.readFileSync(file, 'utf8').split('\n')
  lines.forEach((line, i) => {
    if (line.includes('design-ok')) return
    const at = `${rel}:${i + 1}`
    if (!rel.endsWith('.css')) {
      const m = line.match(/\btext-\[\d+(\.\d+)?px\]/)
      if (m)
        problems.push(
          `${at}  零散字号 ${m[0]}，请用字号阶梯（text-2xs / xs / 13 / sm / 15 / base / lg / xl / 2xl / num-sm / num-lg / code）`,
        )
    }
    if (!colorAllow.some((a) => rel.startsWith(a))) {
      const code = line.replace(/\/\/.*$/, '').replace(/^\s*\*.*$/, '')
      // 阴影里的 rgba 属于阴影样式，放过；其它写死的颜色报出来
      const m = code
        .replace(/shadow-\[[^\]]*\]/g, '')
        .match(/#[0-9a-fA-F]{3,8}\b(?![\w-])|rgba?\(\s*\d|(?<![\w-])hsl\(\s*\d/)
      if (m) problems.push(`${at}  写死的颜色 ${m[0]}，请用 CSS 变量（hsl(var(--xxx))）`)
    }
    if (
      !/^src\/(kit\/display\/(kind|hue)\.tsx?|components\/ui\/misc\.tsx|styles\/|lib\/)/.test(rel)
    ) {
      const m = line.match(/(?<![\w-])(?:--|(?:text|bg|border|fill|stroke|ring)-)hue-[\w-]+/)
      if (m)
        problems.push(
          `${at}  分类色 ${m[0]} 不直接用，对象名称和标签用 KindName、KindTag，分类值用 Tag 的 hue={hueOf(…)}`,
        )
    }
    if (rel.startsWith('src/modules/') && !rel.startsWith('src/modules/components-demo/')) {
      if (
        /<(Badge|StatusDot|Progress)\b[^>]*tone=["']primary["']/.test(line) ||
        /tone:\s*'primary'/.test(line)
      )
        problems.push(
          `${at}  标签、状态点、进度条不用橙色（primary），橙色只给主按钮、标志和加载进度`,
        )
    }
  })
}

if (problems.length) {
  console.error(
    `设计规则检查发现 ${problems.length} 处：\n${problems.map((p) => `  ${p}`).join('\n')}`,
  )
  process.exit(1)
}
console.log(`设计规则检查通过（${files.length} 个文件）`)
