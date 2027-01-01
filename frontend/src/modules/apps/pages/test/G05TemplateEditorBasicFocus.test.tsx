import { describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { mountEnv, refuse } from '@/testing/env'
import { FormNavigation } from '@/kit'
import { Component as AppsRoutes } from '../../routes'

function editor(fields: Record<string, string>) {
  return mountEnv({
    page: () => (
      <FormNavigation>
        <AppsRoutes />
      </FormNavigation>
    ),
    at: 'apps/templates/new',
    perms: ['deploy.template:read', 'deploy.template:write'],
    routes: {
      'POST /deploy/templates': () => refuse(422, '请求参数校验失败', fields),
      '/deploy/step-types': {
        items: [
          {
            type: 'sleepStep',
            displayName: '延时等待',
            category: 'control',
            available: true,
            requires: [],
            inputFields: [{ key: 'seconds', type: 'integer', required: false }],
          },
          {
            type: 'script',
            displayName: '执行脚本',
            category: 'host',
            targetsHosts: true,
            available: false,
            unavailableReason: '本环境还没有在线的 hiops-agent',
            fixPath: '/console/env/lab/assets/nodes',
            requires: ['host_channel', 'registered_script'],
            inputFields: [
              { key: 'scriptId', type: 'string', choice: 'source', required: false },
              { key: 'hosts', type: 'hosts', required: true },
              { key: 'execUser', type: 'string', required: true },
            ],
          },
          {
            type: 'sendFile',
            displayName: '分发文件',
            category: 'host',
            targetsHosts: true,
            available: false,
            unavailableReason: '本环境还没有在线的 hiops-agent',
            fixPath: '/console/env/lab/assets/nodes',
            requires: ['host_channel'],
            inputFields: [
              { key: 'repositoryFileId', type: 'string', choice: 'source', required: false },
              { key: 'targetPath', type: 'string', required: true },
              { key: 'hosts', type: 'hosts', required: true },
              { key: 'user', type: 'string', required: false },
              { key: 'group', type: 'string', required: false },
              { key: 'mode', type: 'integer', required: false },
            ],
          },
        ],
      },
    },
  })
}

describe('P5-24 G05 应用部署 TemplateEditorPage 基础字段 422 回跳聚焦与保稿', () => {
  it('从步骤页保存收到基础字段 name 422 时切回基础页、标红、聚焦并保留草稿', async () => {
    const { writes } = editor({ name: '模板名称包含非法字符' })
    const nameInput = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    fireEvent.change(nameInput, { target: { value: '跨页签保留草稿' } })
    fireEvent.click(screen.getByRole('tab', { name: /步骤/ }))
    expect(screen.queryByLabelText('模板名称')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))

    expect(await screen.findByText('模板名称包含非法字符')).toBeTruthy()
    expect(writes()).toHaveLength(1)
    const restoredName = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    expect(restoredName.value).toBe('跨页签保留草稿')
    await waitFor(() => {
      expect(restoredName.disabled).toBe(false)
      expect(document.activeElement).toBe(restoredName)
    })
  })

  it('空模板名称在步骤页点保存时切回基础页、显示行内错误、聚焦模板名称且不发请求，步骤公共字段错误支持行内展示与点击定位', async () => {
    const { writes, at } = editor({
      'steps[0].name': '步骤名称不能为空',
      'steps[0].policy.timeoutSeconds': '超时超出范围',
    })
    await screen.findByLabelText('模板名称')
    fireEvent.click(screen.getByRole('tab', { name: /步骤/ }))
    // 先添加一步，验证不填名称直接保存会切回基础页、行内报错并聚焦模板名称，且零写请求
    fireEvent.click(await screen.findByRole('button', { name: '添加步骤' }))
    // 共享缺条件提示的“去配置”链接不得落入禁用菜单项，点击可直接跳转配置入口
    const goConfigLink = await screen.findByRole('link', { name: '去配置' })
    expect(goConfigLink.getAttribute('href')).toBe('/console/env/lab/assets/nodes')
    expect(goConfigLink.closest('[aria-disabled="true"],[disabled]')).toBeNull()
    fireEvent.click(await screen.findByText('延时等待'))
    expect(await screen.findByLabelText('步骤名称')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(writes()).toHaveLength(0)
    const nameInput = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    expect(await screen.findByText('请填写模板名称', { selector: "[role='alert']" })).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(nameInput))

    // 填写名称后再保存，命中步骤公共字段 422（name / policy.timeoutSeconds）时行内标错且点击跳转链接聚焦对应控件
    fireEvent.change(nameInput, { target: { value: '步骤错误定位模板' } })
    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(await screen.findByText('步骤名称不能为空', { selector: "[role='alert']" })).toBeTruthy()
    expect(screen.getByText('超时超出范围', { selector: "[role='alert']" })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /第 1 步 · name/ }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('步骤名称')))

    // 重新打开步骤库点击“去配置”可触发未保存离开确认并真实导航至节点配置页
    fireEvent.click(screen.getByRole('button', { name: '添加步骤' }))
    fireEvent.click(await screen.findByRole('link', { name: '去配置' }))
    fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(at()).toBe('apps/templates/new')
    expect((screen.getByLabelText('步骤名称') as HTMLInputElement).value).toBeTruthy()
    if (!screen.queryByRole('link', { name: '去配置' }))
      fireEvent.click(screen.getByRole('button', { name: '添加步骤' }))
    fireEvent.click(await screen.findByRole('link', { name: '去配置' }))
    fireEvent.click(await screen.findByRole('button', { name: '离开' }))
    await waitFor(() => expect(at()).toBe('assets/nodes'))
    expect(writes()).toHaveLength(1)
  })
})
