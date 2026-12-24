import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative, resolve, sep } from 'node:path'
import { describe, expect, it } from 'vitest'
import { envRoleToLevel, normalizeEnvRole } from '@/modules/admin/util'
import { productionConfirmMeta } from '@/lib/env'

function collectFiles(dir: string, match: (path: string) => boolean, skipI18n = true): string[] {
  const out: string[] = []
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) {
      if (name === 'test' || (skipI18n && name === 'i18n')) continue
      out.push(...collectFiles(p, match, skipI18n))
    } else if (match(p)) {
      out.push(p)
    }
  }
  return out
}

function collectTsFiles(dir: string): string[] {
  return collectFiles(
    dir,
    (p) => /\.(ts|tsx)$/.test(p) && !/\.test\.tsx?$/.test(p) && !p.endsWith('schema.d.ts'),
  )
}

describe('W06 & Z6 前端审批清理、只读变更与生产执行确认', () => {
  const featuresRoot = resolve(process.cwd(), 'src/modules')
  const featureFiles = collectTsFiles(featuresRoot)

  it('业务代码不再调用任何 approve、脚本 submit 或变更写接口', () => {
    const hits: string[] = []
    const forbidden = [
      /\/actions\/approve\b/,
      /\/scripts\/approve\b/,
      /\/actions\/submit\b/,
      /\/changes\/[^"'`]+\/actions\b/,
      /\bapproveOpsScript\b/,
      /\bsubmitOpsScript\b/,
      /\bapproveVersionScripts\b/,
      /\bcreateChange\b/,
      /\bexecuteChangeAction\b/,
      /\bexecuteChangeNamedAction\b/,
    ]
    for (const f of featureFiles) {
      const rel = relative(featuresRoot, f).split(sep).join('/')
      const lines = readFileSync(f, 'utf8').split('\n')
      lines.forEach((line, idx) => {
        const trimmed = line.trim()
        if (trimmed.startsWith('//') || trimmed.startsWith('*')) return
        for (const rx of forbidden) {
          if (rx.test(line)) hits.push(`${rel}:${idx + 1}: ${trimmed}`)
        }
      })
    }
    expect(hits).toEqual([])
  })

  it('业务代码不再引用已下线的四项审批/验收权限', () => {
    const hits: string[] = []
    const retired = [
      'ops.script:approve',
      'release.change:accept',
      'approval.request:create',
      'approval.request:decide',
    ]
    for (const f of featureFiles) {
      const rel = relative(featuresRoot, f).split(sep).join('/')
      const src = readFileSync(f, 'utf8')
      for (const perm of retired) {
        if (src.includes(perm)) hits.push(`${rel}: ${perm}`)
      }
    }
    expect(hits).toEqual([])
  })

  it('productionConfirmMeta 在生产环境返回输入环境名称的确认参数，非生产环境返回空配置', () => {
    const prod = productionConfirmMeta(
      {
        id: 'env-prod',
        name: '华东生产',
        class: 'production',
        role: 'operator',
        appId: 'env-prod',
        defaultTarget: 'production',
        legacyDelivery: false,
        selected: true,
      },
      'env-prod',
    )
    expect(prod.isProd).toBe(true)
    expect(prod.confirmEnvironment).toBe('华东生产')
    expect(prod.confirmProps.danger).toBe(true)
    expect(prod.confirmProps.typeKind).toBe('environment')
    expect(prod.confirmProps.typeToConfirm).toBe('华东生产')
    expect(prod.confirmProps.productionLabel).toBe('生产 · 华东生产')

    const staging = productionConfirmMeta(
      {
        id: 'env-stg',
        name: '预发布',
        class: 'staging',
        role: 'operator',
        appId: 'env-stg',
        defaultTarget: 'staging',
        legacyDelivery: false,
        selected: false,
      },
      'env-stg',
    )
    expect(staging.isProd).toBe(false)
    expect(staging.confirmEnvironment).toBeUndefined()
    expect(staging.confirmProps).toEqual({})
  })

  it('环境成员三级角色与后端 level 双向映射正确', () => {
    expect(normalizeEnvRole('admin')).toBe('admin')
    expect(normalizeEnvRole('manage')).toBe('admin')
    expect(normalizeEnvRole(undefined, 'manage')).toBe('admin')
    expect(normalizeEnvRole('operator')).toBe('operator')
    expect(normalizeEnvRole(undefined, 'operate')).toBe('operator')
    expect(normalizeEnvRole('viewer')).toBe('viewer')
    expect(normalizeEnvRole(undefined, 'read')).toBe('viewer')
    expect(envRoleToLevel('admin')).toBe('manage')
    expect(envRoleToLevel('operator')).toBe('operate')
    expect(envRoleToLevel('viewer')).toBe('read')
  })

  it('应用部署、监控检查与运维作业全部文案统一登记语义，不再回退批准或审批旧称', () => {
    const hits: string[] = []
    const scopes = ['apps', 'monitor', 'ops'] as const
    for (const scope of scopes) {
      const jsonFiles = collectFiles(join(featuresRoot, scope), (p) => p.endsWith('.json'), false)
      const i18nFile = resolve(process.cwd(), `src/i18n/zh-CN/features/${scope}.ts`)
      for (const f of [...jsonFiles, i18nFile]) {
        const rel = relative(resolve(process.cwd(), 'src'), f).split(sep).join('/')
        const lines = readFileSync(f, 'utf8').split('\n')
        lines.forEach((line, idx) => {
          const trimmed = line.trim()
          if (trimmed.startsWith('//') || trimmed.startsWith('*')) return
          if (/批准|审批/.test(line)) hits.push(`${rel}:${idx + 1}: ${trimmed}`)
        })
      }
    }
    expect(hits).toEqual([])
  })
})
