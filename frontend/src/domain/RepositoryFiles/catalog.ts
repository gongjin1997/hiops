// 产品版本登记会同时改变软件仓库和发布选项。发布列表还按当前会话的权限分开缓存。
export const softwareCatalog = (env: string) => [env, 'software', 'catalog'] as const
export const warehousePackages = (env: string) => [...softwareCatalog(env), 'warehouse'] as const
export const releasePackages = (env: string) => [...softwareCatalog(env), 'release'] as const
