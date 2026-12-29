import { api } from '@/lib/request/client'
import { describe, expect, it, vi } from 'vitest'
import {
  canTest,
  notifications,
  channelBody,
  createSaveIntent,
  draftErrors,
  readChannels,
  receipt,
  summaryStatus,
  validAddress,
  type Channel,
  type Draft,
  type TestResult,
} from '../notifications'

const item: Channel = {
  id: 'a',
  revision: 3,
  name: '值班组',
  kind: 'webhook',
  enabled: true,
  purposes: ['alert'],
  hasUrl: true,
  urlHost: 'hooks.invalid',
  hasSigningSecret: true,
  lastTest: null,
  updatedAt: '',
}
const result: TestResult = {
  testId: 't',
  channelId: 'a',
  revision: 3,
  status: 'succeeded',
  createdAt: '',
  requestId: 'f1b303',
}
const list = { kinds: [item.kind], purposes: item.purposes, items: [item] }
const draft: Draft = { name: ' Daily ', enabled: true, purposes: ['alert'] }
const endpoint = (scheme: string) => [scheme, '', item.urlHost].join('/')
const address = endpoint('https:')

describe('通知分区开放条件', () => {
  it('缺少能力、未开放方式或未知用途时不显示', () => {
    const empty = { items: [], total: 0 }
    expect(readChannels(empty)).toBeNull()
    expect(
      readChannels({ ...empty, capabilities: { kinds: ['sms'], purposes: ['task'] } }),
    ).toBeNull()
    expect(
      readChannels({ ...empty, capabilities: { kinds: ['smtp'], purposes: ['alert'] } }),
    ).toEqual({ purposes: ['alert'], kinds: ['smtp'], items: [] })
    expect(
      readChannels({ ...empty, capabilities: { kinds: ['webhook'], purposes: ['future'] } }),
    ).toBeNull()
    expect(
      readChannels({ ...empty, capabilities: { kinds: ['webhook'], purposes: ['task'] } }),
    ).toEqual({ kinds: ['webhook'], purposes: ['task'], items: [] })
  })
  it('跨过服务端 200 条的上限读取下一页，保留完整统计', async () => {
    const capabilities = { kinds: ['webhook'], purposes: ['alert'] }
    const items = Array.from({ length: 200 }, (_, i) => ({ ...item, id: String(i) }))
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValueOnce({ items, total: 201, capabilities })
      .mockResolvedValueOnce({ items: [item], total: 201, capabilities })
    try {
      expect((await notifications.list(new AbortController().signal))?.items).toHaveLength(201)
      expect(get.mock.calls[1]?.[1]?.query).toEqual({ page: 2, pageSize: 200 })
    } finally {
      get.mockRestore()
    }
  })
  it.each([undefined, '1', -1, 0, 2, 0.5, Number.MAX_SAFE_INTEGER + 1])(
    '总数 %s 无效或与实际条目不符时，不交付部分渠道',
    async (total) => {
      const get = vi
        .spyOn(api, 'get')
        .mockResolvedValueOnce({ items: [item], total, capabilities: list })
      try {
        await expect(notifications.list(new AbortController().signal)).rejects.toThrow()
        expect(get).toHaveBeenCalledTimes(1)
      } finally {
        get.mockRestore()
      }
    },
  )
  it.each([
    { total: 202 },
    { items: [{ ...item, id: '3' }] },
    { items: [] },
    { capabilities: { kinds: ['smtp'], purposes: ['alert'] } },
  ])('后续页条数、渠道或能力改变时整次读取失败 %o', async (diff) => {
    const items = Array.from({ length: 200 }, (_, i) => ({ ...item, id: String(i) }))
    const first = { items, total: 201, capabilities: list }
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValueOnce(first)
      .mockResolvedValueOnce({ ...first, items: [item], ...diff })
    try {
      await expect(notifications.list(new AbortController().signal)).rejects.toThrow()
    } finally {
      get.mockRestore()
    }
  })
  it('只读取本次开放的用途、主机和当前版本结果，丢弃多余字段及错误文本', () => {
    const extra = {
      ...item,
      urlHost: 'invalid/path',
      url: 'hidden',
      signingSecret: 'hidden',
      lastTest: { ...result, message: 'hidden', requestId: 'invalid/path' },
    }
    const read = readChannels({
      items: [extra],
      total: 1,
      capabilities: { kinds: ['webhook'], purposes: ['task'] },
    })
    expect(read?.items[0]).toMatchObject({ purposes: [], urlHost: '', lastTest: { requestId: '' } })
    expect(JSON.stringify(read)).not.toContain('hidden')
    expect(canTest(read!.items[0])).toBe(false)
  })
})

describe('Webhook 写入与幂等', () => {
  it('去掉名称两端空格，重名不区分大小写，编辑排除自己', () => {
    const rows = { ...list, items: [{ ...item, name: 'daily' }] }
    expect(draftErrors(draft, rows).name).toBeTruthy()
    expect(draftErrors(draft, rows, item)).toEqual({})
    expect(channelBody(draft, rows, item).name).toBe('Daily')
    expect(draftErrors({ ...draft, name: 'a'.repeat(129) }, list).name).toBeTruthy()
    expect(draftErrors({ ...draft, name: '   ' }, list).name).toBeTruthy()
  })
  it('启用时要求有效用途和地址，不能把未开放选项发给后端', () => {
    expect(draftErrors({ ...draft, purposes: ['task'] }, list)).toMatchObject({
      url: expect.any(String),
      purposes: expect.any(String),
    })
    expect(channelBody({ ...draft, purposes: ['task', 'alert'] }, list).purposes).toEqual(['alert'])
    expect(validAddress(address)).toBe(true)
    expect(validAddress(endpoint('http:'))).toBe(false)
    expect(validAddress(address + '#x')).toBe(false)
    expect(validAddress('invalid')).toBe(false)
  })
  it('编辑留空沿用旧值，已有签名时换址不得用清除代替重填', () => {
    expect(channelBody({ ...draft, url: '', signingSecret: '' }, list, item)).toEqual({
      name: 'Daily',
      kind: 'webhook',
      enabled: true,
      purposes: ['alert'],
      revision: 3,
    })
    expect(draftErrors({ ...draft, url: address }, list, item).signingSecret).toBeTruthy()
    expect(
      draftErrors({ ...draft, url: address, clearSigningSecret: true }, list, item)
        .clearSigningSecret,
    ).toBeTruthy()
    expect(channelBody({ ...draft, clearSigningSecret: true }, list, item).clearSigningSecret).toBe(
      true,
    )
  })
  it('停用保留已保存名称与用途，禁用新增无需连接', () => {
    const off = { ...draft, enabled: false, purposes: [], url: 'invalid' }
    expect(draftErrors(off, list)).toEqual({})
    expect(channelBody(off, list, item)).toEqual({
      name: item.name,
      enabled: false,
      purposes: item.purposes,
      revision: 3,
      kind: 'webhook',
    })
    expect(channelBody(off, list)).toEqual({
      name: 'Daily',
      enabled: false,
      purposes: [],
      kind: 'webhook',
    })
    expect(canTest({ ...item, enabled: false })).toBe(false)
  })
  it('相同的请求体复用幂等键，更改名称和版本分别换键', () => {
    const intent = createSaveIntent()
    const body = channelBody(draft, list, item)
    const key = intent(body)
    expect(intent({ ...body })).toBe(key)
    const changed = intent({ ...body, name: 'new' })
    expect(changed).not.toBe(key)
    expect(intent({ ...body, name: 'new', revision: 4 })).not.toBe(changed)
  })
})

describe('测试回执与汇总', () => {
  it('只接收同一渠道、版本和测试编号', () => {
    expect(receipt(result, item, 't')?.status).toBe('succeeded')
    expect(receipt(result, item, 'x')).toBeNull()
    expect(receipt({ ...result, revision: 2 }, item)).toBeNull()
    expect(receipt({ ...result, channelId: 'b' }, item)).toBeNull()
  })
  it('禁用项不参与，失败优先于未测试，单项成功不能覆盖汇总失败', () => {
    const success = { ...item, lastTest: result }
    expect(summaryStatus('unconfigured', [{ ...success, enabled: false }], false)).toBe(
      'unconfigured',
    )
    expect(summaryStatus('configured_tested', [success], false)).toBe('configured_tested')
    expect(summaryStatus('test_failed', [success], false)).toBe('test_failed')
    expect(summaryStatus('configured_tested', [success, item], false)).toBe('configured_untested')
    expect(
      summaryStatus(
        'configured_untested',
        [success, { ...item, lastTest: { ...result, status: 'failed' } }],
        false,
      ),
    ).toBe('test_failed')
  })
  it.each(['pending', 'unknown'] as const)('受理及 %s 不能置绿', (status) => {
    expect(
      summaryStatus('configured_tested', [{ ...item, lastTest: { ...result, status } }], false),
    ).toBe('configured_untested')
    expect(summaryStatus('configured_tested', [{ ...item, lastTest: result }], true)).toBe(
      'configured_untested',
    )
  })
  it('支持 SMTP 渠道校验、脱敏读取与回执数字提取', () => {
    const smtpList = {
      purposes: ['alert' as const, 'task' as const],
      kinds: ['webhook' as const, 'smtp' as const],
      items: [],
    }
    const smtpDraft: Draft = {
      kind: 'smtp',
      name: '值班邮箱',
      enabled: true,
      purposes: ['alert'],
      smtpHost: '127.0.0.1',
      smtpPort: 2525,
      smtpTlsMode: 'starttls',
      smtpFrom: 'ops@hiops.local',
      smtpToText: 'a@hiops.local\nb@hiops.local',
      smtpUsername: 'mailer',
      smtpPassword: 'secret-password',
    }
    expect(draftErrors(smtpDraft, smtpList)).toEqual({})
    expect(channelBody(smtpDraft, smtpList)).toEqual({
      name: '值班邮箱',
      kind: 'smtp',
      enabled: true,
      purposes: ['alert'],
      smtpHost: '127.0.0.1',
      smtpPort: 2525,
      smtpTlsMode: 'starttls',
      smtpFrom: 'ops@hiops.local',
      smtpTo: ['a@hiops.local', 'b@hiops.local'],
      smtpUsername: 'mailer',
      smtpPassword: 'secret-password',
    })
    const smtpChannel: Channel = {
      id: 'm1',
      revision: 2,
      name: '值班邮箱',
      kind: 'smtp',
      enabled: true,
      purposes: ['alert'],
      urlHost: '127.0.0.1:2525',
      hasUrl: true,
      hasSigningSecret: false,
      smtpHost: '127.0.0.1',
      smtpPort: 2525,
      smtpTlsMode: 'starttls',
      smtpFrom: 'ops@hiops.local',
      smtpTo: ['a@hiops.local'],
      smtpUsername: 'mailer',
      hasSmtpPassword: true,
      lastTest: null,
      updatedAt: '',
    }
    const read = readChannels({
      items: [{ ...smtpChannel, smtpPassword: 'hidden-password' } as Channel],
      total: 1,
      capabilities: { kinds: ['smtp'], purposes: ['alert'] },
    })
    expect(JSON.stringify(read)).not.toContain('hidden-password')
    expect(canTest(read!.items[0])).toBe(true)
    const failed = receipt(
      {
        ...result,
        channelId: 'm1',
        revision: 2,
        status: 'failed',
        message: '邮件服务器认证失败（SMTP 535） hidden-password',
      },
      smtpChannel,
    )
    expect(failed?.smtpCode).toBe('535')
    expect(JSON.stringify(failed)).not.toContain('hidden-password')
  })
})
