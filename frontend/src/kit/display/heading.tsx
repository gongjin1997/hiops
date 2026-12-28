import * as React from 'react'

const HeadingLevel = React.createContext<'h2' | 'h3'>('h2')

/** 有自己标题的卡片、弹窗、抽屉用它包住正文：里面的分节标题降一级。 */
export function UnderHeading({ children }: { children: React.ReactNode }) {
  return <HeadingLevel.Provider value="h3">{children}</HeadingLevel.Provider>
}

/**
 * 分节标题：页面里是 h2，有标题的卡片、弹窗、抽屉里是 h3。读屏软件按层级跳转，不能缺级。
 * 字号由各组件自己定，和级别无关。
 */
export function SectionHeading(props: React.HTMLAttributes<HTMLHeadingElement>) {
  return React.createElement(React.useContext(HeadingLevel), props)
}
