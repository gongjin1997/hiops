// 按视口宽度切换排版的钩子（DESIGN.md 3.6）。外壳和底座里少数要换结构（不只是换样式）的地方用它：
// 手机上分栏改成上下排、表格不钉列、工具栏换成两行。只换样式的，直接写 @media，不用这个钩子。
import { useEffect, useState } from "react";

/** 手机的断点：视口窄于 768（DESIGN.md 3.6 的最后一档）。样式里的 @media (max-width: 767px) 与它对应。 */
export const PHONE_QUERY = "(max-width: 767px)";

const read = (query: string) => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(query).matches;

/** 媒体查询是否命中，随视口变化更新；没有 matchMedia（部分测试环境）时为 false。 */
export function useMedia(query: string): boolean {
  const [match, setMatch] = useState(() => read(query));
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(query);
    const on = () => setMatch(mq.matches);
    on();
    mq.addEventListener?.("change", on);
    return () => mq.removeEventListener?.("change", on);
  }, [query]);
  return match;
}

/** 视口是不是手机宽度（窄于 768）。 */
export const usePhone = () => useMedia(PHONE_QUERY);

/** 不撑满视口的排版：视口矮于 600 或窄于 768 时，卡片按内容高度、内容区整体滚动（DESIGN.md 3.4 兜底、3.6）。
 *  样式里的 @media (max-height: 599px), (max-width: 767px) 与它对应。 */
export const FLOW_QUERY = "(max-height: 599px), (max-width: 767px)";
export const useFlowLayout = () => useMedia(FLOW_QUERY);
