// @vitest-environment node
// 配置中心分组纯函数单测：批量粘贴 键=值 解析（F14）、文件语言推导与紧凑过滤。
import { describe, expect, it } from 'vitest'
import { compact } from '@/lib/utils'
import { languageOf, parseKeyValueLines } from '../kv'

describe('配置中心辅助函数', () => {
  it('批量粘贴正确解析 键=值、忽略空行与注释、保留后者并记录无效行号', () => {
    const res = parseKeyValueLines(
      [
        '# 注释行',
        'DB_HOST = 10.0.0.12',
        'DB_PORT=5432',
        'INVALID_LINE',
        'DB_HOST=10.0.0.99',
        'URL=https://example.com?a=1&b=2',
      ].join('\n'),
    )
    expect(res.entries).toEqual([
      { key: 'DB_HOST', value: '10.0.0.99', line: 5 },
      { key: 'DB_PORT', value: '5432', line: 3 },
      { key: 'URL', value: 'https://example.com?a=1&b=2', line: 6 },
    ])
    expect(res.badLines).toEqual([4])
  })

  it('按文件后缀推导正确的代码高亮语言', () => {
    expect(languageOf('application.yaml')).toBe('yaml')
    expect(languageOf('deploy.YML')).toBe('yaml')
    expect(languageOf('settings.json')).toBe('json')
    expect(languageOf('init.sh')).toBe('shell')
    expect(languageOf('check.py')).toBe('python')
    expect(languageOf('V1__init.sql')).toBe('sql')
    expect(languageOf('application.properties')).toBe('text')
  })

  it('compact 过滤掉条件为假的占位项并保持顺序', () => {
    expect(compact(['a', false, null, 'b', undefined, 'c'])).toEqual(['a', 'b', 'c'])
  })
})
