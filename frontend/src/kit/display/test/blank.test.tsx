import { expect, it } from 'vitest'
import { CopyText, Duration, Person, RowActions, Tag, Time } from '@/kit'
import { isBlank } from '../blank'

it.each([
  ['空串', ''],
  ['没有值', undefined],
  ['横线', '—'],
  ['只包着横线的元素', <span key="a">—</span>],
  ['一串空值', [null, '—']],
  ['没有时间', <Time key="a" value={undefined} />],
  ['没有时长', <Duration key="a" seconds={null} />],
  ['没有人名', <Person key="a" name="" />],
  ['一个能做的都没有的行内操作', <RowActions key="a" actions={[false, undefined]} />],
])('算没有值：%s', (_, node) => expect(isBlank(node)).toBe(true))

it.each([
  ['零', 0],
  ['文字', '运行中'],
  ['有内容的标签', <Tag key="a">生产</Tag>],
  ['有值的编号', <CopyText key="a" value="run1" />],
  ['时长为零', <Duration key="a" seconds={0} />],
  ['图标这类没有文字的元素', <i key="a" />],
  ['有一个能做的', <RowActions key="a" actions={[{ key: 'x', label: '编辑', to: '/x' }]} />],
])('算有值：%s', (_, node) => expect(isBlank(node)).toBe(false))
