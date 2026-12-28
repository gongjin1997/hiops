import { describe, expect, it } from 'vitest'
import { incidentName } from '../incidentName'

describe('告警名称', () => {
  it('接口告警写中文名，不露出路由模板', () => {
    const route = 'POST /api/v1/environments/{project}/gateway/invoke/{rule}'
    expect(incidentName({ kind: 'api', name: route, sourceId: route })).toBe('提交 · 接口调用')
    expect(incidentName({ kind: 'api', name: route })).toBe('提交 · 接口调用')
  })

  it('服务检查去掉服务端加的前缀，其他来源原样显示', () => {
    expect(incidentName({ kind: 'service_check', name: '服务检查连续失败：发票识别接口' })).toBe(
      '发票识别接口',
    )
    expect(incidentName({ kind: 'node', name: 'app-04' })).toBe('app-04')
  })
})
