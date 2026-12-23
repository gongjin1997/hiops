/** 全局配置 */
export const appConfig = {
  /** 界面上的简称；全称“汉得基础架构运维平台” */
  title: '运维平台',
  /** 接口前缀 */
  apiBase: '/api',
  /** 浏览器里存东西用的前缀 */
  storagePrefix: 'hiops:',
  /** 请求超时（毫秒）；上传不限时 */
  requestTimeout: 30_000,
  pagination: { pageSize: 20, pageSizeOptions: [10, 20, 50, 100] },
  /** 登录后默认进入的页面 */
  homePath: '/installs',
  loginPath: '/login',
} as const
