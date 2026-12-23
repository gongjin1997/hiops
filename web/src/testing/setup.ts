// Vitest 的 jsdom 环境补齐组件库依赖的浏览器接口。
import { toast as sonner } from "sonner";
import { afterEach } from "vitest";
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
if (!("ResizeObserver" in globalThis)) {
  (globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver = ResizeObserverStub;
}
if (typeof window !== "undefined" && !window.matchMedia) {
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
    }) as unknown as MediaQueryList;
}

// jsdom 没有的指针和滚动接口，Radix 的菜单、下拉、弹层要用
if (typeof window !== "undefined") {
  if (!("PointerEvent" in window)) {
    class PointerEventStub extends MouseEvent {
      readonly pointerId: number;
      readonly pointerType: string;
      constructor(type: string, init: PointerEventInit = {}) {
        super(type, init);
        this.pointerId = init.pointerId ?? 1;
        this.pointerType = init.pointerType ?? "mouse";
      }
    }
    (window as unknown as { PointerEvent: typeof PointerEventStub }).PointerEvent = PointerEventStub;
  }
  const proto = Element.prototype;
  proto.hasPointerCapture ??= () => false;
  proto.setPointerCapture ??= () => undefined;
  proto.releasePointerCapture ??= () => undefined;
  proto.scrollIntoView ??= () => undefined;
  proto.scrollTo ??= () => undefined;

  // 真实浏览器里点一下是 pointerdown、mousedown、click 三个事件，Radix 的菜单按钮在 pointerdown 时打开；
  // 测试里的 fireEvent.click 只派发最后一个，这里替它补上前面的。
  let pressed: EventTarget | null = null;
  document.addEventListener("pointerdown", (e) => { pressed = e.target; }, true);
  document.addEventListener("click", (e) => {
    const target = e.target as Element | null;
    const trigger = target?.closest?.('[aria-haspopup="menu"]');
    if (trigger && pressed !== target) {
      trigger.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, button: 0 }));
    }
    pressed = null;
  }, true);
}

// 提示条存在 sonner 的全局状态里，不清掉会带到下一个用例
afterEach(() => {
  sonner.dismiss();
});
