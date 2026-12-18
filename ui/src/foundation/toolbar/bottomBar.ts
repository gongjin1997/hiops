// 手机底部操作栏（DESIGN.md 5.7）：页面级操作放到屏幕底部，拇指够得着。一页只有一条：
// 先挂上的工具栏（通常是列表页主表格的）占用它，后来的（详情里子表的工具栏）照常把操作排在自己那一行。
// 占用期间 <html> 上挂 data-hi-actionbar，外壳据此给内容区底部留出操作栏的高度。
import { useLayoutEffect, useReducer, useState } from "react";

const claims: symbol[] = [];
const listeners = new Set<() => void>();
const notify = () => {
  document.documentElement.toggleAttribute("data-hi-actionbar", claims.length > 0);
  listeners.forEach((f) => f());
};

/** 申请底部操作栏：返回这一个工具栏现在是不是它的主人。 */
export function useBottomBar(want: boolean): boolean {
  const [id] = useState(() => Symbol("bottom-bar"));
  const [, rerender] = useReducer((n: number) => n + 1, 0);
  useLayoutEffect(() => {
    if (!want) return;
    listeners.add(rerender);
    claims.push(id);
    notify();
    return () => {
      listeners.delete(rerender);
      const i = claims.indexOf(id);
      if (i >= 0) claims.splice(i, 1);
      notify();
    };
  }, [want, id]);
  return want && claims[0] === id;
}
