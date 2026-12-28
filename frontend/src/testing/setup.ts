// Vitest 的 jsdom 环境补齐组件库依赖的浏览器接口。
import { configure } from '@testing-library/dom'
import { toast as sonner } from 'sonner'
import { afterEach } from 'vitest'

// 并行运行时，懒加载路由、读取本地文件和渲染弹层可能跨过默认的 1 秒。
// 仍按 DOM 变化立即检查断言，各用例显式设置的时间限制优先。
configure({ asyncUtilTimeout: 3000 })

class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
if (!('ResizeObserver' in globalThis)) {
  ;(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver =
    ResizeObserverStub
}
if (typeof window !== 'undefined' && !window.matchMedia) {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }) as unknown as MediaQueryList
}

// Response 是 Node 的，给出的 Blob 不是 jsdom 的那一种，页面认不出来；换成 jsdom 的
Response.prototype.blob = async function (this: Response) {
  const type = this.headers.get('Content-Type') ?? ''
  return new Blob([new Uint8Array(await this.arrayBuffer())], { type })
}

// jsdom 没有的指针和滚动接口，Radix 的菜单、下拉、弹层要用
if (typeof window !== 'undefined') {
  if (!('PointerEvent' in window)) {
    class PointerEventStub extends MouseEvent {
      readonly pointerId: number
      readonly pointerType: string
      constructor(type: string, init: PointerEventInit = {}) {
        super(type, init)
        this.pointerId = init.pointerId ?? 1
        this.pointerType = init.pointerType ?? 'mouse'
      }
    }
    ;(window as unknown as { PointerEvent: typeof PointerEventStub }).PointerEvent =
      PointerEventStub
  }
  const proto = Element.prototype
  proto.hasPointerCapture ??= () => false
  proto.setPointerCapture ??= () => undefined
  proto.releasePointerCapture ??= () => undefined
  proto.scrollIntoView ??= () => undefined
  proto.scrollTo ??= () => undefined

  // CodeMirror 会在脚本变化时测量光标。jsdom 没有排版，文本范围也使用元素的空几何结果。
  Range.prototype.getClientRects ??= () => document.createElement('span').getClientRects()
  Range.prototype.getBoundingClientRect ??= () => new DOMRect()

  // Radix 的勾选框和单选项是按钮，状态写在 aria-checked 上；测试照原生控件的写法读 checked
  Object.defineProperty(HTMLButtonElement.prototype, 'checked', {
    configurable: true,
    get(this: HTMLButtonElement) {
      return this.getAttribute('aria-checked') === 'true'
    },
  })

  // 真实浏览器里点一下是 pointerdown、mousedown、click 三个事件，Radix 的菜单按钮在 pointerdown 时打开，
  // 标签页在 mousedown 时切换；测试里的 fireEvent.click 只派发最后一个，这里替它补上前面的。
  let pressed: EventTarget | null = null
  const press = (e: Event) => {
    pressed = e.target
  }
  document.addEventListener('pointerdown', press, true)
  document.addEventListener('mousedown', press, true)
  document.addEventListener(
    'click',
    (e) => {
      const target = e.target as Element | null
      const trigger = target?.closest?.('[aria-haspopup="menu"]')
      if (trigger && pressed !== target) {
        trigger.dispatchEvent(
          new PointerEvent('pointerdown', { bubbles: true, cancelable: true, button: 0 }),
        )
      }
      const tab = target?.closest?.('[role="tab"]')
      if (tab && pressed !== target)
        tab.dispatchEvent(
          new MouseEvent('mousedown', { bubbles: true, cancelable: true, button: 0 }),
        )
      pressed = null
    },
    true,
  )
}

// 提示条存在 sonner 的全局状态里，不清掉会带到下一个用例
afterEach(() => {
  sonner.dismiss()
})
