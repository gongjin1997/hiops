import { expect, it } from 'vitest'
import type { Task, TaskStatus } from '@/types/api'
import { createLogReader } from '../log-reader'
import { focusOf } from '../steps'

const tasks = (...all: TaskStatus[]): Task[] =>
  all.map((status, id) => ({
    id,
    step: id,
    hostId: '',
    hostName: '',
    hostIp: '',
    online: true,
    role: '',
    status,
    attempt: 1,
    error: '',
    startedAt: ['waiting', 'pending', 'canceled'].includes(status) ? null : 1,
    finishedAt: null,
  }))

it('默认看最该看的一件：失败的、正在做的、轮到了的、最后做完的', () => {
  expect(focusOf(tasks('success', 'failed', 'running'))?.id).toBe(1)
  expect(focusOf(tasks('success', 'pending', 'running'))?.id).toBe(2)
  expect(focusOf(tasks('success', 'pending', 'waiting'))?.id).toBe(1)
  expect(focusOf(tasks('success', 'success', 'canceled'))?.id).toBe(1)
  expect(focusOf(tasks('waiting', 'waiting'))?.id).toBe(0)
  expect(focusOf([])).toBeUndefined()
})

it('日志分段到达：一行分两段到也只算一行', () => {
  const read = createLogReader()
  expect(read('开始\n蓝').lines).toEqual(['开始', '蓝'])
  expect(read('色 完\n').lines).toEqual(['开始', '蓝色 完'])
  expect(read('下载\n10%\r').lines).toEqual(['开始', '蓝色 完', '下载', '10%\r'])
  expect(read('55%\r').lines.at(-1)).toBe('10%\r55%\r') // 回车覆盖由 parseAnsi 处理
})

it('日志太长时丢掉最前面的，记着丢了几行，行号接着算', () => {
  const read = createLogReader(2)
  expect(read('1\n2\n')).toEqual({ lines: ['1', '2'], first: 0 })
  expect(read('3\n4')).toEqual({ lines: ['2', '3', '4'], first: 1 })
})
