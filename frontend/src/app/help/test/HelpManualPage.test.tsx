// 离线逐菜单用户手册（/console/help）一致性与交互验收测试。
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { allPages, NAV } from '../../nav'
import { filterManual, MANUAL_DOC, parseManualMarkdown } from '../parseManual'
import { HelpManualPage } from '../HelpManualPage'

function stubMatchMedia(matcher: (query: string) => boolean) {
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      matches: matcher(query),
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  )
}

function renderManual(initialEntry = '/console/help') {
  const router = createMemoryRouter([{ path: '/console/help', element: <HelpManualPage /> }], {
    initialEntries: [initialEntry],
  })
  render(
    <TestShell>
      <RouterProvider router={router} />
    </TestShell>,
  )
  return { router }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('用户手册同源一致性与全菜单覆盖', () => {
  const repoRoot = resolve(process.cwd(), '..')
  const diskManual = readFileSync(resolve(repoRoot, 'docs/用户手册.md'), 'utf8')
  const navGo = readFileSync(resolve(repoRoot, 'backend/internal/iam/menu/navigation.go'), 'utf8')

  it('前端帮助页正文与 docs/用户手册.md 完全同源', () => {
    expect(MANUAL_DOC).toEqual(parseManualMarkdown(diskManual))
    expect(MANUAL_DOC.title).toContain('用户手册')
    expect(MANUAL_DOC.groups.map((g) => g.title)).toEqual(
      expect.arrayContaining([
        '快速入门与通用操作',
        expect.stringMatching(/^典型场景/),
        '常见阻塞与配套文档',
      ]),
    )
  })

  it('逐一覆盖后端 navigation.go 与前端 nav.ts 的全部 10 个一级菜单和 38 个二级菜单（含上游服务）', () => {
    const backendDefs = Array.from(
      navGo.matchAll(
        /Key:\s*"([^"]+)",(?:\s*ParentKey:\s*"([^"]+)",)?\s*DefaultName:\s*"([^"]+)"/g,
      ),
      (m) => ({ key: m[1], parent: m[2] ?? '', name: m[3] }),
    )
    expect(backendDefs).toHaveLength(48)

    const groupTitles = new Set(MANUAL_DOC.groups.map((g) => g.title))
    const sectionTitles = new Set(MANUAL_DOC.sections.map((s) => s.title))

    for (const def of backendDefs) {
      if (!def.parent) {
        expect(groupTitles.has(def.name), `缺少一级菜单分组：${def.name}`).toBe(true)
      } else {
        expect(sectionTitles.has(def.name), `缺少二级菜单章节：${def.name}`).toBe(true)
      }
    }

    for (const group of NAV) {
      expect(groupTitles.has(group.label), `缺少前端分组：${group.label}`).toBe(true)
    }

    for (const page of allPages()) {
      const sec = MANUAL_DOC.sections.find((s) => s.navKey === page.key)
      expect(sec, `菜单 ${page.key}（${page.label}）未映射到手册章节`).toBeDefined()
      expect(sec!.blocks.length, `菜单 ${page.label} 正文不能为空`).toBeGreaterThan(0)
      expect(sec!.routePath).toBeTruthy()
    }

    // 核心通用主题与端到端示例完整存在
    for (const topic of [
      '登录与首次改密',
      '环境与平台范围',
      '导航、全局搜索与快捷键',
      '权限级别说明',
      '个人账号',
      '高频问题速查',
      '配套文档',
    ]) {
      expect(sectionTitles.has(topic), `缺少通用章节：${topic}`).toBe(true)
    }
    expect(MANUAL_DOC.groups.some((g) => g.title.includes('典型场景'))).toBe(true)
  })

  it.each([
    ['接入已有 REDIS_PORT', '模板管理'],
    ['从脚本生成 消息队列', '用模板准备缺少的基础服务'],
    ['orders.jar deployment.yaml', '引入产品版本'],
    ['采用配置建议 Kubernetes', '选择交付目标并确认参数'],
    ['未配置检查 验收', '预检、执行与验收'],
    ['数据库回退 回退脚本', '版本升级与回滚'],
  ])('可从离线帮助检索产品交付示例 %s', (query, title) => {
    const titles = filterManual(MANUAL_DOC, query).flatMap((g) =>
      g.sections.map((s) => s.section.title),
    )
    expect(titles.some((t) => t.endsWith(title))).toBe(true)
  })

  it('用户手册不含外链、原始 HTML、内部工单号、本地实例端口或已退役入口', () => {
    expect(diskManual).not.toMatch(/\[[^\]]+\]\(https?:\/\/[^)]+\)/)
    expect(diskManual).not.toMatch(/<(?:script|iframe|img|div|span|table|br|a\s)[^>]*>/i)
    expect(diskManual).not.toMatch(/\b(?:P[0-8]-\d+|ISS-\d+|W0\d|W1\d|D[2-7]\d|#197)\b/)
    expect(diskManual).not.toMatch(/\b(?:17880|18090|18290)\b/)
    expect(diskManual).not.toMatch(/docs\/refactor|系统分析现状|迁移对照|审批中心|\/activate/)

    // 相对 Markdown 链接仅允许指向发行包内并列的同级手册
    const relLinks = Array.from(
      diskManual.matchAll(/\[[^\]]+\]\(([^)#]+)(?:#[^)]*)?\)/g),
      (m) => m[1],
    )
    expect(relLinks.length).toBeGreaterThan(0)
    for (const target of relLinks) {
      expect(['运维手册.md', '接口文档.md', '开发指南.md']).toContain(target)
    }
  })

  it('支持按业务关键词与多关键字检索章节', () => {
    const byKeyword = filterManual(MANUAL_DOC, '拨测')
    expect(byKeyword.flatMap((g) => g.sections.map((s) => s.section.title))).toContain('服务检查')

    const products = filterManual(MANUAL_DOC, 'jar部署')
    expect(products.flatMap((g) => g.sections.map((s) => s.section.navKey))).toContain(
      'delivery.versions',
    )

    const byUpstream = filterManual(MANUAL_DOC, '上游服务 HTTPS')
    expect(byUpstream.flatMap((g) => g.sections.map((s) => s.section.navKey))).toContain(
      'api.upstreams',
    )

    const parsed = parseManualMarkdown(
      '# 测试\n\n## 分组\n\n### 小节\n\n含 <script>alert(1)</script> 文本',
    )
    expect(parsed.sections[0]?.blocks[0]).toEqual({
      type: 'paragraph',
      content: [{ type: 'text', text: '含 <script>alert(1)</script> 文本' }],
    })
  })
})

describe('离线帮助页交互、搜索与窄屏抽屉显示', () => {
  it('桌面端支持目录切换、实时搜索（含业务关键词）、空态重置与上下章跳转，且无外部链接', async () => {
    stubMatchMedia(() => false)
    const { router } = renderManual('/console/help')

    // 左侧目录展示环境与平台范围等章节，正文默认展示首章
    expect(await screen.findByText('环境与平台范围')).toBeTruthy()
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('登录与首次改密')

    // 点击目录切换到“上游服务”
    fireEvent.click(screen.getByRole('button', { name: '上游服务' }))
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('上游服务')
    expect(screen.getAllByText('/console/env/{env}/api/upstreams').length).toBeGreaterThanOrEqual(1)
    expect(router.state.location.search).toContain('section=api.upstreams')

    // 搜索关键词“拨测”可命中“服务检查”（SearchInput 带防抖，使用 findBy* 等待生效）
    const searchInput = screen.getByPlaceholderText('搜索菜单名或关键词')
    fireEvent.change(searchInput, { target: { value: '拨测' } })
    expect(await screen.findByText(/共匹配/)).toBeTruthy()
    fireEvent.click(await screen.findByTitle('服务检查'))
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('服务检查')

    // 搜索无结果时展示空态并可一键清除
    fireEvent.change(searchInput, { target: { value: '不存在的随机关键字xyz' } })
    expect((await screen.findAllByText('未找到匹配的章节')).length).toBeGreaterThan(0)
    fireEvent.click(screen.getAllByRole('button', { name: '清除搜索' })[0])
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('服务检查')

    // 下一章按钮可正常顺序推进
    fireEvent.click(screen.getByRole('button', { name: /下一章：/ }))
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('审计日志')

    // 配套文档章节以离线标签展示，不生成外部 http 链接或 404 相对链接
    fireEvent.click(screen.getByRole('button', { name: '配套文档' }))
    expect(screen.getByText('配套文档 docs/运维手册.md')).toBeTruthy()
    const article = screen.getByRole('article', { name: '配套文档' })
    expect(within(article).queryAllByRole('link')).toHaveLength(0)
  })

  it('支持合法中文与键名深链接，遇到不完整百分号编码锚点时安全回退且搜索保持可用', async () => {
    stubMatchMedia(() => false)
    renderManual('/console/help?section=apps.templates')
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('模板管理')
    expect(screen.getAllByText('/console/env/{env}/apps/templates').length).toBeGreaterThanOrEqual(
      1,
    )
    expect(document.querySelector('script')).toBeNull()
    cleanup()

    // 合法中文百分号编码深链接
    renderManual('/console/help#%E4%B8%8A%E6%B8%B8%E6%9C%8D%E5%8A%A1')
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('上游服务')
    expect(screen.getAllByText('/console/env/{env}/api/upstreams').length).toBeGreaterThanOrEqual(1)
    cleanup()

    // 不完整百分号编码锚点：不抛 URIError，安全回退到首章且搜索仍可用
    renderManual('/console/help#%E0%A4%A')
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('登录与首次改密')
    const searchInput = screen.getByPlaceholderText('搜索菜单名或关键词')
    fireEvent.change(searchInput, { target: { value: '上游服务' } })
    expect(await screen.findByText(/共匹配/)).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: /上游服务/ }))
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('上游服务')
  })

  it('窄屏保留完整的长章节名，并能从页尾翻页和返回', () => {
    stubMatchMedia((q) => q.includes('max-width: 767px') || q.includes('max-width: 991px'))
    renderManual(`/console/help?section=${encodeURIComponent('先选入口')}`)
    const first = '第一步　建环境并核对接入条件'
    const second = '第二步　用模板准备缺少的基础服务'
    fireEvent.click(screen.getByRole('button', { name: `下一章：${first}` }))
    fireEvent.click(screen.getByRole('button', { name: `下一章：${second}` }))
    expect(screen.getByRole('article', { name: second })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: `上一章：${first}` }))
    expect(screen.getByRole('article', { name: first })).toBeTruthy()
  })

  it('手机/窄屏（<= 767px）目录收起为底部抽屉，选章后回到正文且支持空搜索清除', async () => {
    stubMatchMedia((q) => q.includes('max-width: 767px') || q.includes('max-width: 991px'))
    renderManual('/console/help')

    // SideList 在手机端收起为顶部一行选择按钮
    const picker = screen.getByRole('button', { name: /手册目录/ })
    expect(picker.getAttribute('aria-haspopup')).toBe('dialog')
    fireEvent.click(picker)

    // 抽屉内支持空搜索与清除，再点击“执行节点”切换正文并回到正文区域
    const dialog = await screen.findByRole('dialog')
    const mobileSearch = within(dialog).getByPlaceholderText('搜索菜单名或关键词')
    fireEvent.change(mobileSearch, { target: { value: '不存在的关键字xyz' } })
    expect(await within(dialog).findByText('未找到匹配的章节')).toBeTruthy()
    fireEvent.change(mobileSearch, { target: { value: '' } })

    fireEvent.click(await within(dialog).findByRole('button', { name: '执行节点' }))
    expect(screen.getByRole('heading', { level: 2 }).textContent).toBe('执行节点')
    expect(screen.getAllByText('/console/env/{env}/assets/nodes').length).toBeGreaterThanOrEqual(1)
    expect(document.activeElement).toBe(screen.getByRole('article', { name: '执行节点' }))
  })
})
