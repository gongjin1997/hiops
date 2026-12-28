// A04 前端代码自动检查（DESIGN.md「硬规则」 R1/R5/D24、评审文档 A04 第 2 条）：
// 1. R1：业务页面不允许把 <CodeEditor 或 <Input.TextArea 绑定到 JSON/YAML 表单字段（例外清单：脚本、SQL、配置文件/容器清单、kubeconfig、只读 CodeViewer、原始请求体）；
// 2. R5：业务代码不允许直接调用 toLocaleString / toLocaleDateString / toLocaleTimeString / toISOString 来格式化展示时间；
// 3. D24 / deprecated：业务代码不得调用已废弃或下线的审批、激活、自定义角色、用户组、服务账号、收窄策略等接口路径；
// 5. 兼容：Chrome 88 没有、core-js 也垫不了的接口不能用；复制统一走 @/lib/compat/clipboard；不引用 antd。
// 4. W08：业务与通用组件代码禁止自建状态色板（*Tone / *_TONE / Record<..., Tone> / 返回 Tone 的函数），禁止界面字典直接 `[x] ?? x` / `[x] || x` 透出原始枚举码（请用 <Status> / statusOf / labelOf）。
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

const srcRoot = fileURLToPath(new URL('../src', import.meta.url))
const modulesRoot = join(srcRoot, 'modules')
const openapiPath = fileURLToPath(new URL('../../docs/api/openapi.yaml', import.meta.url))

const files = []
const walk = (dir, skipShowcase = false) => {
  if (!existsSync(dir)) return
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) {
      if (name === 'test' || (skipShowcase && name === 'showcase')) continue
      walk(p, skipShowcase)
    } else if (/\.(ts|tsx)$/.test(p) && !/\.test\.tsx?$/.test(p)) {
      files.push(p)
    }
  }
}
walk(modulesRoot)
walk(join(srcRoot, 'domain'))
walk(join(srcRoot, 'kit'))
walk(join(srcRoot, 'app'), true)

// 从 OpenAPI 读取标为 deprecated: true 的路径（若存在）并合并已下线接口清单（D24）。
const forbiddenPaths = [
  '/account/activate',
  '/approvals',
  '/actions/approve',
  '/scripts/approve',
  '/actions/submit',
  '/system/roles',
  '/system/groups',
  '/system/service-accounts',
  '/system/bindings',
  '/narrowing-policies',
  '/operation-risk',
]

if (existsSync(openapiPath)) {
  const spec = readFileSync(openapiPath, 'utf8')
  let currentPath = ''
  for (const line of spec.split('\n')) {
    const pm = line.match(/^  (\/api\/v1\/[^\s:]+):\s*$/)
    if (pm) {
      currentPath = pm[1].replace(/^\/api\/v1/, '')
      continue
    }
    if (currentPath && /^\s+deprecated:\s*true\b/.test(line)) {
      const normalized = currentPath.replace(/\{[^}]+\}/g, '')
      if (normalized && !forbiddenPaths.includes(normalized)) forbiddenPaths.push(normalized)
    }
  }
}

// R1 允许使用 CodeEditor(json/yaml) 的路径白名单（脚本、SQL、配置文件/容器清单）。
const R1_CODE_EDITOR_ALLOW = [
  'config/pages/ConfigFilesPage.tsx',
  'config/sections/ContainerManifestsPane.tsx',
  'config/sections/CreateManifestDrawer.tsx',
  'ops/pages/',
]

// W08 结构性白名单：仅允许蜂窝图共享图形组件内部的 SVG 调色元组，以及交付蜂窝图内部状态键归一化（非界面展示文案）。
const W08_TONE_ALLOW = new Set(['domain/Hex/HexGrid.tsx'])
const W08_FALLBACK_ALLOW = new Set(['modules/delivery/util.ts'])

// 运行时接口：core-js 垫不了的（浏览器自己的接口）和容易误用的，写出来就报。
const JS_APIS = [
  [/\bstructuredClone\(/, 'structuredClone（Chrome 98）'],
  [/\.startViewTransition\(/, 'View Transitions（Chrome 111）'],
  [/\.(showPopover|hidePopover|togglePopover)\(|\bpopover=/, 'Popover API（Chrome 114）'],
  [/\bscrollend\b|onScrollEnd/, 'scrollend 事件（Chrome 114）'],
  [/\.checkVisibility\(/, 'Element.checkVisibility（Chrome 105）'],
  [/\bIntl\.DurationFormat\b/, 'Intl.DurationFormat（Chrome 129）'],
]

const problems = []
const checkCompat = (rel, line, at) => {
  if (rel.startsWith('lib/compat/')) return
  for (const [rx, what] of JS_APIS)
    if (rx.test(line)) problems.push(`${at} ${what}，Chrome 88 不支持`)
  if (/\bnavigator\.clipboard\b/.test(line))
    problems.push(
      `${at} 复制用 @/lib/compat/clipboard 的 copyText（HTTP 访问时 navigator.clipboard 不存在）`,
    )
  if (rel.endsWith('.tsx') && /\sinert(\s*=|\s*\/?>|\s+[a-zA-Z{])/.test(line))
    problems.push(`${at} inert（Chrome 102）：保存中锁定表单用表单的 disabled`)
  if (/from ["'](antd|@ant-design\/|@\/foundation)/.test(line))
    problems.push(`${at} 界面只用 @/kit，不引用 antd`)
}

for (const file of files) {
  const rel = relative(srcRoot, file).split(sep).join('/')
  const isModule = rel.startsWith('modules/')
  const moduleRel = isModule ? rel.slice('modules/'.length) : ''
  const src = readFileSync(file, 'utf8')
  const lines = src.split('\n')

  const lineAt = (index) => src.slice(0, index).split('\n').length
  // 格式化以后一个标签、一个表达式常常折成几行，这两条在整个文件上匹配
  // R1：非白名单页面禁止将 CodeEditor 设为 json/yaml 编辑模式。DESIGN.md「步骤编排器」「硬规则」 R1 的原始请求体（RawJson）例外。
  if (
    isModule &&
    moduleRel !== 'apps/apiStep/rawJson/RawJson.tsx' &&
    !R1_CODE_EDITOR_ALLOW.some((p) => moduleRel.startsWith(p))
  ) {
    for (const tag of src.matchAll(/<CodeEditor\b[\s\S]{0,2000}?(?:\/>|<\/CodeEditor>)/g)) {
      if (/language=\{?["'](?:json|yaml)["']\}?/.test(tag[0]))
        problems.push(
          `src/${rel}:${lineAt(tag.index)} 禁止在表单中手写 JSON/YAML 编辑器，请使用结构化控件（R1）`,
        )
    }
  }
  // W08：禁止界面消息字典用 `[x] ?? x` 或 `[x] || x` 直接回退原始英文码，请改用 labelOf / <Status>。
  if (!W08_FALLBACK_ALLOW.has(rel)) {
    for (const hit of src.matchAll(
      /\b[A-Za-z_][A-Za-z0-9_.]*\[([a-zA-Z0-9_.]+)\]\s*(?:\?\?|\|\|)\s*\1\b/g,
    ))
      problems.push(
        `src/${rel}:${lineAt(hit.index)} 禁止界面字典直接 [x] ?? x / [x] || x 回退原始枚举码，请使用 labelOf 或 <Status>（W08）`,
      )
  }

  lines.forEach((line, i) => {
    const at = `src/${rel}:${i + 1}`
    const trimmed = line.trim()
    if (trimmed.startsWith('//') || trimmed.startsWith('*') || trimmed.startsWith('/*')) return
    checkCompat(rel, line, at)

    if (isModule) {
      // 1. R5：禁止直接调用原生时间格式化（应走 <Time /> 或 @/lib/format）。
      if (/\.(toLocaleString|toLocaleDateString|toLocaleTimeString|toISOString)\s*\(/.test(line)) {
        problems.push(`${at} 禁止直接调用原生时间格式化方法，请使用 <Time /> 或 @/lib/format（R5）`)
      }

      // 3. 禁止调用已下线或 OpenAPI deprecated 接口。
      for (const fp of forbiddenPaths) {
        const rx = new RegExp(
          `["'\`][^"'\`]*${fp.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?:[/"'\`?]|$)`,
        )
        if (rx.test(line)) {
          problems.push(`${at} 禁止调用已废弃或下线接口路径 ${fp}（A04 / D24）`)
        }
      }
    }

    // 5. 兼容：Chrome 88 没有、core-js 也垫不了的接口不能用；复制统一走 @/lib/compat/clipboard；不引用 antd。
    // 4. W08：禁止业务模块与通用组件自建状态色板函数/表或直接返回 Tone（请统一使用 @/lib/status 与 <Status>）。
    if (
      !W08_TONE_ALLOW.has(rel) &&
      (/\b(?:export\s+)?(?:function\s+\w*Tone\s*\(|const\s+(?:\w*Tone|[A-Z0-9_]+_TONE)\s*[=:])/.test(
        line,
      ) ||
        /\bRecord<[^>\n]+,\s*Tone\s*>/.test(line) ||
        /\)\s*:\s*(?:Tone|\{\s*tone\s*:\s*Tone\b)/.test(line))
    ) {
      problems.push(
        `${at} 禁止在 lib/status 与底座以外自建状态色板或返回 Tone，请统一使用 @/lib/status 与 <Status>（W08）`,
      )
    }
  })
}

if (problems.length) {
  console.error(problems.join('\n'))
  console.error(`前端规则检查未通过：${problems.length} 处`)
  process.exit(1)
}
console.log(`前端规则检查通过（R1 / R5 / D24 / W08 / 兼容）：${files.length} 个源码文件`)
