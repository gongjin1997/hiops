// 按位置定尺寸（DESIGN.md 5.1）：卡片头右侧、提示条、区块状态里的按钮一律小号。
// 由底座在这些位置统一设定，页面不写 size，同一位置的按钮就不会大小不齐；显式写了 size 的仍以显式为准。
import type { ReactNode } from "react";
import { ConfigProvider } from "antd";

export function SmallSize({ children }: { children: ReactNode }) {
  return <ConfigProvider componentSize="small">{children}</ConfigProvider>;
}
