import { fireEvent, screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'
import { StepOrchestrator } from '../../sections/StepOrchestrator'
import { HostActionNotice } from '../RegistrationGuidance'
import O from '../messages.json'

const files = (...keys: string[]) => [
  { key: 'hosts', type: 'hosts', required: true },
  { key: 'execUser', type: 'string', required: true },
  {
    key: 'fileParams',
    type: 'array',
    required: true,
    fields: keys.map((key) => ({ key, type: 'string', required: true })),
  },
]
const host = { category: 'host', targetsHosts: true, available: true }
const copyFile = {
  ...host,
  type: 'copyFile',
  displayName: '复制文件',
  description: '复制说明',
  inputFields: files('srcPath', 'destPath'),
}

it.each([
  {
    name: '能登记脚本、能看节点',
    perms: ['ops.record:read', 'ops.script:write', 'node.agent:read'],
    links: [O.goScriptsRegister, O.goNodes],
  },
  { name: '只能看脚本', perms: ['ops.record:read'], links: [O.goScriptsView] },
  { name: '都看不了', perms: ['deploy.template:read'], links: [] },
])('$name 时只给能去的入口，不能登记时写明找谁', ({ perms, links }) => {
  mountEnv({
    page: () => <HostActionNotice env="lab" body={O.agent} version="1.2.0" />,
    at: 'apps',
    perms,
  })
  expect(screen.queryAllByRole('link').map((link) => link.textContent)).toEqual(links)
  expect(screen.getByText(O.versionPrefix + '1.2.0')).toBeTruthy()
  expect(!screen.queryByText(O.needScriptWrite)).toBe(perms.includes('ops.script:write'))
})

it('建堆栈时提示会核对脚本登记；被拒时写出服务端的原因', async () => {
  const { writes } = mountEnv({
    page: Component,
    at: 'apps/records/new?templateId=t&templateVersion=1.2.0',
    perms: ['deploy.template:read', 'deploy.stack:execute', 'ops.record:read'],
    routes: {
      '/deploy/step-types': { items: [copyFile] },
      '/deploy/templates/t/versions': {
        templateId: 't',
        currentVersion: '1.2.0',
        revision: 'r',
        items: [{ version: '1.2.0', revision: 'r', current: true, stepCount: 1, runGroups: [] }],
      },
      '/deploy/templates/t/versions/1.2.0': {
        id: 't',
        name: '复制模板',
        version: '1.2.0',
        revision: 'r',
        parameters: [],
        steps: [
          {
            key: 's1',
            name: '复制配置',
            type: 'copyFile',
            config: {
              hosts: ['node-1'],
              execUser: 'runner',
              fileParams: [{ srcPath: '/srv/a', destPath: '/srv/b' }],
            },
          },
        ],
      },
      'POST /deploy/stacks': refuse(422, '请先登记这一步用的脚本', {
        'steps[0].config': '脚本还没有登记',
      }),
    },
  })
  await screen.findByText(O.stackHint)
  const submit = screen.getByRole<HTMLButtonElement>('button', {
    name: msg.apps.stacks.createPage.submit,
  })
  await waitFor(() => expect(submit.disabled).toBe(false))
  fireEvent.click(submit)
  await screen.findByText(/脚本还没有登记|请先登记这一步用的脚本/)
  expect(writes()).toHaveLength(1)
})

it('替换文本和解压写明要用的命令；还不能用的步骤也写', async () => {
  const types = [
    copyFile,
    {
      ...host,
      type: 'sedProfile',
      displayName: '文本替换',
      description: '替换文本要用 python3',
      inputFields: files('filePath', 'oldStr', 'newStr'),
    },
    {
      ...host,
      type: 'uncompress',
      displayName: '解压',
      description: '解压要用 python3',
      available: false,
      unavailableReason: '本环境还没有在线的 hiops-agent',
      inputFields: files('filePath', 'destPath'),
    },
  ]
  const steps = types.map(({ type, displayName }) => ({
    key: type,
    name: displayName + '步骤',
    type,
    config: { hosts: [], execUser: '', fileParams: [{}] },
  }))
  mountEnv({
    page: () => <StepOrchestrator env="lab" steps={steps} onChange={() => undefined} />,
    at: 'apps',
    perms: ['deploy.template:write', 'ops.record:read', 'ops.script:write'],
    routes: { '/deploy/step-types': { items: types } },
  })
  await screen.findByText(O.agent)
  expect(screen.queryByText('复制说明')).toBeNull()
  fireEvent.click(screen.getByText('文本替换步骤'))
  await screen.findByText('替换文本要用 python3')
  fireEvent.click(screen.getByText('解压步骤'))
  await screen.findByText('解压要用 python3')
})
