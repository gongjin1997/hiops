// 容器查询（@container）要到 Chrome 105 才有。需要按元素自身宽度换排版的组件，用这个钩子量出宽度，
// 再写成 data-width 之类的属性交给样式（DESIGN.md 1.3）。量不到时（未挂载、测试环境）返回 0。
import { useLayoutEffect, useState, type RefObject } from "react";

export function useElementWidth(ref: RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    setWidth(Math.round(el.getBoundingClientRect().width));
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      const box = entries[0]?.contentRect;
      if (box) setWidth(Math.round(box.width));
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, [ref]);
  return width;
}

/** 宽度落在哪一档：width 为 0（量不到）时返回 undefined，按最宽的排版显示。 */
export function widthBand<T extends string>(width: number, bands: readonly (readonly [max: number, name: T])[]): T | undefined {
  if (!width) return undefined;
  for (const [max, name] of bands) if (width <= max) return name;
  return undefined;
}
