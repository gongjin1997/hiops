// W14 前端与后端契约一致性检查：
// 1. frontend/src 中引用的每一个权限项字符串，必须存在于 backend/internal/iam/perm/permissions.go 的权限目录中；
// 2. frontend/src/app/nav.ts 的每一个 backendKey，必须存在于 backend/internal/iam/menu/navigation.go 的菜单目录中，反向亦然。
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

const repoRoot = fileURLToPath(new URL('../..', import.meta.url))
const uiSrc = join(repoRoot, 'frontend/src')
const permFile = join(repoRoot, 'backend/internal/iam/perm/permissions.go')
const navBackendFile = join(repoRoot, 'backend/internal/iam/menu/navigation.go')
const navFrontendFile = join(repoRoot, 'frontend/src/app/nav.ts')

// 后端与前端菜单键已完全对齐（11 一级 + 45 二级 = 56 项），无待清理豁免键。
const PENDING_Z7_BACKEND_KEYS = new Set()

// 1. 解析后端权限目录（Perm* = "domain.resource:action"）
const permSrc = readFileSync(permFile, 'utf8')
const backendPerms = new Set()
for (const m of permSrc.matchAll(/Perm\w+\s*=\s*"([a-z0-9_.-]+:[a-z0-9_-]+)"/g)) {
  backendPerms.add(m[1])
}
if (backendPerms.size === 0) {
  console.error('未能从 backend/internal/iam/perm/permissions.go 解析到任何权限项')
  process.exit(1)
}

// 2. 解析后端菜单键目录（Key: "..."）
const navBackendSrc = readFileSync(navBackendFile, 'utf8')
const backendMenuKeys = new Set()
for (const m of navBackendSrc.matchAll(/\{\s*Key:\s*"([^"]+)"/g)) {
  backendMenuKeys.add(m[1])
}
if (backendMenuKeys.size === 0) {
  console.error('未能从 backend/internal/iam/menu/navigation.go 解析到任何菜单键')
  process.exit(1)
}

// 3. 解析前端 nav.ts 的全部 backendKey
const navFrontendSrc = readFileSync(navFrontendFile, 'utf8')
const frontendMenuKeys = new Set()
for (const m of navFrontendSrc.matchAll(/backendKey:\s*["']([^"']+)["']/g)) {
  frontendMenuKeys.add(m[1])
}
for (const m of navFrontendSrc.matchAll(/leaf\(\s*["'][^"']+["']\s*,\s*["']([^"']+)["']/g)) {
  frontendMenuKeys.add(m[1])
}

const problems = []

// 校验菜单键双向一致性
for (const key of frontendMenuKeys) {
  if (!backendMenuKeys.has(key)) {
    problems.push(`菜单键缺失（前端 nav.ts -> 后端 navigation.go）："${key}" 不在后端菜单目录中`)
  }
}
for (const key of backendMenuKeys) {
  if (!frontendMenuKeys.has(key) && !PENDING_Z7_BACKEND_KEYS.has(key)) {
    problems.push(
      `菜单键多余（后端 navigation.go -> 前端 nav.ts）："${key}" 未出现在前端 nav.ts 中`,
    )
  }
}

// 4. 扫描 frontend/src 下所有非测试 .ts/.tsx 文件中的权限项字符串
const uiFiles = []
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) {
      if (name === 'test' || name === 'i18n') continue
      walk(p)
    } else if (/\.(ts|tsx)$/.test(p) && !/\.test\.tsx?$/.test(p) && !p.endsWith('schema.d.ts')) {
      uiFiles.push(p)
    }
  }
}
walk(uiSrc)

// 匹配类似 "delivery.project:read"、"system.service_account:write" 的权限项字面量
const PERM_LITERAL_RX = /["']([a-z][a-z0-9_-]*\.[a-z][a-z0-9_-]*:[a-z][a-z0-9_-]*)["']/g
const seenPerms = new Set()

for (const file of uiFiles) {
  const rel = relative(repoRoot, file).split(sep).join('/')
  const lines = readFileSync(file, 'utf8').split('\n')
  lines.forEach((line, idx) => {
    const trimmed = line.trim()
    if (trimmed.startsWith('//') || trimmed.startsWith('*')) return
    for (const m of line.matchAll(PERM_LITERAL_RX)) {
      const code = m[1]
      // 跳过明显像 URL host:port 的串（冒号后是纯数字）
      if (/:\d+$/.test(code)) continue
      seenPerms.add(code)
      if (!backendPerms.has(code)) {
        problems.push(`${rel}:${idx + 1} 引用了后端不存在的权限项 "${code}"`)
      }
    }
  })
}

if (problems.length > 0) {
  console.error('前后端权限与菜单契约检查未通过：')
  for (const p of problems) console.error('  - ' + p)
  process.exit(1)
}

console.log(
  `前后端契约检查通过：校验 ${seenPerms.size} 个权限项（后端共 ${backendPerms.size} 个）、${frontendMenuKeys.size} 个前端菜单键（后端共 ${backendMenuKeys.size} 个）`,
)
