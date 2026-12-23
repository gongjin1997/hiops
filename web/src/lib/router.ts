/**
 * 路由的唯一入口：页面和组件都从这里引入，不直接引 react-router。
 * 脚手架默认用 TanStack Router；运维平台的地址是对外约定（通知、工单、收藏里都有），
 * 又大量依赖“带来处的盖层地址”和嵌套匹配，所以沿用 react-router，换库时只改这一个文件。
 */
export * from 'react-router'
