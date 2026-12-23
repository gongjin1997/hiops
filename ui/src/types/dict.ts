import { defineDict } from '@/lib/dict'
import type { Role } from './api'

/** 几个页面都用到的固定选项 */
export const roles = defineDict<Role>([
  { value: 'admin', label: '管理员', description: '什么都能做' },
  { value: 'operator', label: '实施', description: '接机器、装软件、看密码，不能改系统设置' },
  { value: 'viewer', label: '只读', description: '只能看，看不到密码' },
])
export const packageKinds = defineDict<'base' | 'product'>([
  { value: 'base', label: '基础环境' },
  { value: 'product', label: '产品' },
])
