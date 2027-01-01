import type { ScriptSummary } from '@/api/schema'
import { expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { msg } from '@/i18n'
import { list, mountEnv, refuse, type Call } from '@/testing/env'
import { findOption } from '@/testing/select'
import { Component } from '../../routes'
import { prepare, targets } from '../draft'
import L from '../messages.json'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))

const install: ScriptSummary = {
  id: 'a',
  scriptName: '安装基础库',
  envId: 'lab',
  scriptDesc: '',
  type: 'shell',
  sha256: 'a'.repeat(64),
  executeUser: 'setup',
  revision: 1,
  status: 'approved',
  statusLabel: '',
  sizeBytes: 14,
  platformParams: ['HIOPS_HOST', 'HIOPS_PORT', 'HIOPS_PRODUCT'],
  paramRules: {
    HIOPS_HOST: '.+',
    HIOPS_PORT: '[0-9]{0,5}',
    HIOPS_PRODUCT: '.*',
    DB_PORT: '[0-9]+',
    INSTALL_ROOT: '.+',
  },
  grade: 'ordinary',
}
const check: ScriptSummary = {
  ...install,
  id: 'b',
  scriptName: '验证数据库',
  sha256: 'b'.repeat(64),
  executeUser: 'service',
  sizeBytes: 14,
  paramRules: { DB_PORT: '[0-9]+', DB_JDBC_URL: '.+' },
}
const permissions = [
  'deploy.template:read',
  'deploy.template:write',
  'ops.record:read',
  'config.item:read',
  'config.item:write',
]
function page(scripts: ScriptSummary[] = [install, check], perms = permissions, online = true) {
  return mountEnv({
    page: Component,
    at: 'apps/templates/new',
    perms,
    routes: {
      '/deploy/step-types': () =>
        list([
          {
            type: 'script',
            displayName: '执行脚本',
            available: online && scripts.length > 0,
            unavailableReason: !online
              ? '缺少在线节点'
              : scripts.length
                ? undefined
                : '尚未登记脚本',
            category: 'host',
            targetsHosts: true,
            inputFields: [
              { key: 'scriptId', type: 'string' },
              { key: 'execUser', type: 'string' },
            ],
          },
          {
            type: 'updateConfig',
            displayName: '更新配置',
            category: 'config',
            available: true,
            inputFields: [{ key: 'configs', type: 'configUpdates' }],
          },
        ]),
      '/ops/scripts': () => list([...scripts]),
      'POST /deploy/templates': () => refuse(422, '校验失败', { name: '名称已被占用' }),
    },
  })
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const select = async (name: string, option: string) => {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name }))
  fireEvent.click(await findOption(option))
}
async function pick() {
  await click(L.start)
  await select(L.install, '安装基础库 (shell)')
  await select(L.check, '验证数据库 (shell)')
}

it('仅生成草稿，用户确认保存后才发送。保留名称和说明，检查通过后只登记勾选的参数', async () => {
  const view = page()
  fireEvent.change(await screen.findByLabelText('模板名称'), { target: { value: '金丝雀环境' } })
  fireEvent.change(screen.getByLabelText('说明'), { target: { value: '现场甲' } })
  await pick()
  expect(screen.queryByRole('checkbox', { name: 'INSTALL_ROOT' })).toBeNull()
  fireEvent.click(await screen.findByRole('checkbox', { name: 'DB_PORT' }))
  await click(L.apply)
  await waitFor(() => expect(screen.queryByText(L.start)).toBeNull())
  expect(view.writes()).toHaveLength(0)
  await click('保存模板')
  await screen.findByText('名称已被占用')
  expect(view.writes()).toHaveLength(1)
  const body = view.writes()[0].body
  expect(body).toMatchObject({ name: '金丝雀环境', description: '现场甲', version: '1.0.0' })
  expect(body.parameters.map((p: { key: string }) => p.key)).toEqual([
    'db.hosts',
    'DB_PORT',
    'INSTALL_ROOT',
    'DB_JDBC_URL',
  ])
  expect(body.steps).toMatchObject([
    {
      key: 'install',
      type: 'script',
      config: {
        execUser: 'setup',
        scriptId: 'a',
        scriptDigest: install.sha256,
        hosts: '${db.hosts}',
        params: { DB_PORT: '${DB_PORT}', INSTALL_ROOT: '${INSTALL_ROOT}' },
      },
    },
    {
      key: 'check',
      type: 'script',
      dependsOn: ['install'],
      config: {
        execUser: 'service',
        scriptId: 'b',
        scriptDigest: check.sha256,
        hosts: '${db.hosts}',
        params: { DB_JDBC_URL: '${DB_JDBC_URL}', DB_PORT: '${DB_PORT}' },
      },
    },
    {
      key: 'register',
      type: 'updateConfig',
      dependsOn: ['check'],
      config: { configs: [{ parameter: 'DB_PORT' }] },
    },
  ])
  expect(JSON.stringify(body)).not.toMatch(
    /HIOPS_HOST|HIOPS_PORT|HIOPS_PRODUCT|setup-database|check-database/,
  )
})

it('没有配置写权限也能生成两步并保存，安装和检查必须独立', async () => {
  const view = page([install, check], permissions.slice(0, 3))
  await click(L.start)
  await select(L.kind, L.k8s)
  await screen.findByText(L.cluster)
  await select(L.install, '安装基础库 (shell)')
  await select(L.check, '安装基础库 (shell)')
  expect(await screen.findByText(L.distinct)).toBeTruthy()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
  await select(L.check, '验证数据库 (shell)')
  await screen.findByText(L.cannotPublish)
  await click(L.apply)
  await click('保存模板')
  await screen.findByText('名称已被占用')
  expect(view.writes()[0].body.steps).toHaveLength(2)
  expect(view.writes()[0].body.parameters[0].key).toBe('k8s.hosts')
})

it('空环境明确指向脚本仓库，不虚构安装步骤', async () => {
  const view = page([])
  await click(L.start)
  await screen.findByText(L.empty)
  expect(screen.queryByRole('button', { name: /新建脚本/ })).toBeNull()
  expect(screen.getByRole('link', { name: /脚本仓库/ }).getAttribute('href')).toContain(
    '/ops/scripts',
  )
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
  expect(view.writes()).toEqual([])
})

it.each([true, false])(
  '空环境在原草稿登记脚本后按当前环境核对执行条件，只保存引用，节点在线 %s',
  async (online) => {
    const items: ScriptSummary[] = []
    const view = page(items, [...permissions, 'ops.script:write'], online)
    view.answer('/ops/accounts/candidates', list([{ id: 'svc', name: 'svc', disabled: false }]))
    let staged: { sha256: string; sizeBytes: number }
    view.answer('POST /ops/scripts/uploads', ({ body }: Call) => {
      staged = { sha256: body.sha256, sizeBytes: Number(body.sizeBytes) }
      return { id: 'u', chunkBytes: 4194304, ready: true, receivedBytes: body.sizeBytes }
    })
    view.answer('POST /ops/scripts', ({ body }: Call) => {
      expect(body.uploadId).toBe('u')
      expect(body.content).toBeUndefined()
      const summary = {
        ...install,
        ...body,
        id: 'script-' + items.length,
        ...staged,
        platformParams: [],
      }
      items.push(summary)
      return Response.json(summary, { status: 201 })
    })
    await click(L.start)
    await select(L.kind, L.mq)
    for (const [label, name] of [
      [L.install, '安装消息'],
      [L.check, '验证消息'],
    ]) {
      await click('新建脚本 · ' + label)
      fireEvent.change(await screen.findByLabelText(msg.ops.scripts.name), {
        target: { value: name },
      })
      fireEvent.change(await screen.findByLabelText(msg.ops.scripts.content), {
        target: { value: 'echo ' + name },
      })
      await click(msg.common.create)
      await screen.findByText(name + ' (shell)')
    }
    await select(L.account, 'svc')
    await waitFor(() =>
      expect(screen.getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(false),
    )
    await click(L.apply)
    await waitFor(() => expect(screen.queryByText(L.start)).toBeNull())
    expect(view.writes().map(({ path }) => path)).toEqual([
      '/ops/scripts/uploads',
      '/ops/scripts',
      '/ops/scripts/uploads',
      '/ops/scripts',
    ])
    await waitFor(() => expect(!!screen.queryByText(/2 个步骤缺执行条件/)).toBe(!online))
    await click('保存模板')
    await screen.findByText('名称已被占用')
    const { parameters, steps } = view.writes()[4].body
    expect(parameters[0].key).toBe('mq.hosts')
    expect(steps).toMatchObject(
      items.map(({ id, sha256 }) => ({
        config: { scriptId: id, scriptDigest: sha256, execUser: 'svc' },
      })),
    )
    expect(JSON.stringify(steps)).not.toContain('echo')
  },
)

it('登记草稿不会随权限恢复重新出现', async () => {
  const rights = [...permissions, 'ops.script:write']
  const view = page([], rights)
  await click(L.start)
  await click('新建脚本 · ' + L.install)
  fireEvent.change(await screen.findByLabelText(msg.ops.scripts.name), {
    target: { value: '临时安装' },
  })
  view.grant(permissions)
  await screen.findByText(L.empty)
  view.grant(rights)
  await screen.findByRole('button', { name: '新建脚本 · ' + L.install })
  expect(screen.queryByLabelText(msg.ops.scripts.name)).toBeNull()
  expect(view.writes()).toEqual([])
})

it('敏感声明不能生成模板', async () => {
  page([{ ...install, paramRules: { DB_PASSWORD: '.+' } }, check])
  await pick()
  await screen.findByText(/声明了敏感参数/)
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
})

it('脚本目录不能混入其他环境的登记', async () => {
  page([install, { ...check, envId: 'other' }])
  await click(L.start)
  await screen.findAllByText(/无法完整读取/)
  expect(screen.queryByText('验证数据库 (shell)')).toBeNull()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.apply }).disabled).toBe(true)
})

it.each(targets)('%s 主机分开选择，不覆盖脚本登记的账号，不登记检查以外的参数', (kind) => {
  const output = prepare(kind, { ...install, executeUser: undefined }, check, 'local', [
    'DB_PORT',
    'HIOPS_HOST',
    'INSTALL_ROOT',
  ])
  expect(output.parameters[0]).toMatchObject({ key: kind + '.hosts', required: true, type: 'host' })
  expect(output.steps.map((step) => step.config?.execUser)).toEqual(['local', 'service', undefined])
  expect(output.steps[2].config).toEqual({ configs: [{ parameter: 'DB_PORT' }] })
})

it('按两个脚本的声明和所选环境输出合并必填项', async () => {
  const setup = {
    ...install,
    optionalParams: ['DB_PORT', 'INSTALL_ROOT'],
    paramRules: { DB_PORT: '[0-9]*', INSTALL_ROOT: '.*' },
  }
  const ready = {
    ...check,
    optionalParams: ['DB_JDBC_URL'],
    paramRules: { DB_PORT: '[0-9]+', DB_JDBC_URL: '.*' },
  }
  const view = page([setup, ready])
  await pick()
  await screen.findByText('* DB_PORT、INSTALL_ROOT、DB_JDBC_URL')
  fireEvent.click(screen.getByRole('checkbox', { name: 'DB_JDBC_URL' }))
  expect(screen.getByText('* DB_PORT、INSTALL_ROOT、* DB_JDBC_URL')).toBeDefined()
  expect(prepare('db', setup, ready, '', ['DB_JDBC_URL']).parameters).toMatchObject([
    { key: 'db.hosts', required: true },
    { key: 'DB_PORT', required: true },
    { key: 'INSTALL_ROOT', required: false },
    { key: 'DB_JDBC_URL', required: true },
  ])
  expect(view.writes()).toEqual([])
})
