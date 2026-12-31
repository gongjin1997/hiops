import { vi } from 'vitest'

/** 1280 × 720 下表格有多宽：整张卡片，和分栏卡片的右栏 */
export const NARROW_TABLE = 1006 // 卡片外宽 1008，左右各有 1 像素边框
export const NARROW_PANE = 768

/**
 * jsdom 量不到宽度，按宽度出现的列（showFrom）会全部显示。这里让表格量出指定的宽度，
 * 用例结束后由 vi.restoreAllMocks 恢复。
 */
export function stubTableWidth(width: number) {
  const real = HTMLElement.prototype.getBoundingClientRect
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
    this: HTMLElement,
  ) {
    return 'tableScroll' in this.dataset ? new DOMRect(0, 0, width, 0) : real.call(this)
  })
}
