import { msg } from '@/i18n'
import M from './gatewayMessages.json'

/** 参数类型的中文名：新类型加上旧数据里的静态、映射两种 */
export const parameterTypes: Record<string, string> = {
  ...msg.api.rules.form.paramTypes,
  config: M.legacyStatic,
  mapping: M.legacyMapping,
}
