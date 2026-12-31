// @vitest-environment node
// 构建时的导航校验（DESIGN.md「导航」「检查」导航校验）：校验失败则构建失败。
import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { allPages, NAV, shortcuts } from '../nav'

const routerSource = readFileSync(fileURLToPath(new URL('../router.tsx', import.meta.url)), 'utf8')

describe('导航清单', () => {
  it('10 个一级菜单、38 个二级菜单，名称都是四个字', () => {
    expect(NAV).toHaveLength(10)
    const leaves = NAV.flatMap((g) => g.children ?? [])
    expect(leaves).toHaveLength(38)
    for (const g of NAV) expect([...g.label], g.label).toHaveLength(4)
    for (const l of leaves) expect([...l.label], l.label).toHaveLength(4)
  })

  it('全局搜索按功能归属找到唯一的维护页', () => {
    for (const [term, key] of Object.entries({
      环境参数: 'config.items',
      服务参数: 'config.items',
      部署规划: 'delivery.projects',
      证书: 'config.certificates',
      回滚: 'apps.records',
    })) {
      expect(
        allPages()
          .filter((p) => p.keywords.some((v) => v === term))
          .map((p) => p.key),
      ).toEqual([key])
    }
  })

  it('快速操作只对应一个有权限的菜单和一个可打开的地址', () => {
    const pages = allPages()
    for (const s of shortcuts) {
      expect(pages.find((p) => p.key === s.parent)?.item?.path).toBe(
        s.path.split(/[/?]/).slice(0, 2).join('/'),
      )
    }
    expect(new Set(shortcuts.map((s) => s.path)).size).toEqual(shortcuts.length)
    expect(shortcuts.find((s) => s.label === '快速发布')?.path).toEqual('apps/records?publish=1')
  })

  it('键、路径、后端菜单键不重复', () => {
    const pages = allPages()
    const keys = pages.map((p) => p.key)
    expect(new Set(keys).size).toBe(keys.length)
    const paths = pages.map((p) => `${p.group.scope}:${p.item?.path ?? p.group.path}`)
    expect(new Set(paths).size).toBe(paths.length)
    const backend = NAV.flatMap((g) => [
      g.backendKey,
      ...(g.children ?? []).map((c) => c.backendKey),
    ])
    expect(new Set(backend).size).toBe(backend.length)
  })

  it('业务关键词只属于实际存在的页面，不与菜单名重复', () => {
    const seen = new Map<string, string>()
    const names = new Set(allPages().map((p) => p.label))
    const pages = new Set(allPages().map((p) => p.key))
    expect(Object.keys(msg.shell.keywords).filter((key) => !pages.has(key))).toEqual([])
    for (const p of allPages()) {
      for (const a of p.keywords) {
        expect(seen.has(a), `关键词“${a}”同时属于 ${seen.get(a)} 和 ${p.key}`).toBe(false)
        expect(names.has(a), `关键词“${a}”和页面名重复`).toBe(false)
        seen.set(a, p.key)
      }
    }
  })

  it('每个导航项都解析到路由表里的一个分组，没有死链', () => {
    for (const p of allPages()) {
      const first = (p.item?.path ?? p.group.path ?? '').split('/')[0] ?? ''
      if (p.group.scope === 'platform') {
        expect(routerSource).toMatch(/path: ['"]\/console\/admin['"]/)
      } else {
        expect(routerSource, `${p.key} 的分组 ${first} 没有路由`).toMatch(
          new RegExp(`group\\(\\s*['"]${first}/\\*['"]`),
        )
      }
    }
  })

  it('系统管理下只放平台级页面，环境内的业务页面不放在 admin 下', () => {
    for (const g of NAV) {
      if (g.scope === 'platform') expect(g.key).toBe('admin')
      else for (const c of g.children ?? []) expect(c.path.startsWith('admin')).toBe(false)
    }
  })

  it('每个二级菜单都声明了进入所需的权限项', () => {
    for (const l of NAV.flatMap((g) => g.children ?? []))
      expect(l.perms.length, l.key).toBeGreaterThan(0)
  })
})
