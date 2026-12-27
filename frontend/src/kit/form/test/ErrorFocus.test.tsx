// 受控字段的表单提交没通过时滚到第一个出错的字段并聚焦（DESIGN.md「表单」）；服务端错误到达时定位一次，错误清掉时不动焦点。
import { useRef, useState } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { Button, Input } from '@/kit'
import { Field, useErrorFocus } from '@/kit'
import { Notice } from '@/kit'

const scrolled: Element[] = []
beforeEach(() => {
  scrolled.length = 0
  Element.prototype.scrollIntoView = vi.fn(function (this: Element) {
    scrolled.push(this)
  })
})
afterEach(() => {
  cleanup()
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
})

function Sample({ hostOnly, blocked }: { hostOnly?: boolean; blocked?: boolean }) {
  const root = useRef<HTMLDivElement>(null)
  const [tried, setTried] = useState(false)
  const [name, setName] = useState('')
  const [server, setServer] = useState<string>()
  const show = useErrorFocus(root, server)
  return (
    <>
      <div ref={root}>
        {blocked && <Notice type="error">来源没有读到</Notice>}
        <Field label="说明">
          <Input />
        </Field>
        {!hostOnly && !blocked && (
          <Field label="名称" error={server ?? (tried && !name ? '请输入名称' : undefined)}>
            <Input
              value={name}
              onChange={(e) => {
                setName(e.target.value)
                setServer(undefined)
              }}
            />
          </Field>
        )}
        {hostOnly && (
          <Field label="主机" error={tried ? '请选择主机' : undefined}>
            <Button>选择主机</Button>
          </Field>
        )}
      </div>
      <Button
        onClick={() => {
          setTried(true)
          show()
        }}
      >
        提交
      </Button>
      <Button onClick={() => setServer('名称已被使用')}>服务端拒绝</Button>
    </>
  )
}
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }))

it('提交没通过时聚焦第一个出错的字段；焦点移走后再点提交，重新定位', () => {
  render(<Sample />)
  press('提交')
  expect(document.activeElement).toBe(screen.getByLabelText('名称'))
  expect(scrolled).toHaveLength(1)
  screen.getByLabelText('说明').focus()
  press('提交')
  expect(document.activeElement).toBe(screen.getByLabelText('名称'))
})

it('服务端错误到达时定位；改动后错误清掉，不再抢焦点', () => {
  render(<Sample />)
  press('服务端拒绝')
  expect(document.activeElement).toBe(screen.getByLabelText('名称'))
  scrolled.length = 0
  screen.getByLabelText('说明').focus()
  fireEvent.change(screen.getByLabelText('名称'), { target: { value: '新名称' } })
  expect(document.activeElement).toBe(screen.getByLabelText('说明'))
  expect(scrolled).toHaveLength(0)
})

it('字段里没有输入框时聚焦它的按钮', () => {
  render(<Sample hostOnly />)
  press('提交')
  expect(document.activeElement).toBe(screen.getByRole('button', { name: '选择主机' }))
})

it('没有出错的字段时，滚到第一条提示，不改焦点', () => {
  render(<Sample blocked />)
  press('提交')
  expect(scrolled).toHaveLength(1)
  expect(scrolled[0].textContent).toContain('来源没有读到')
})
