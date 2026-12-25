// 消息目录（DESIGN.md「文案」）。本次只提供简体中文；组件里不写中文字面量，一律从这里取。
// 基础文案放在 zh-CN/，各业务分组文案按分组拆分在 zh-CN/features/ 下。
import { common } from './zh-CN/common'
import { kinds } from './zh-CN/kinds'
import { sheet } from './zh-CN/sheet'
import { shell } from './zh-CN/shell'
import { showcase } from './zh-CN/showcase'
import { status } from './zh-CN/status'
import { account } from './zh-CN/account'
import { auth } from './zh-CN/auth'
import { home } from './zh-CN/features/home'
import { delivery } from './zh-CN/features/delivery'
import { release } from './zh-CN/features/release'
import { apps } from './zh-CN/features/apps'
import { assets } from './zh-CN/features/assets'
import { config } from './zh-CN/features/config'
import { ops } from './zh-CN/features/ops'
import { apiMsg } from './zh-CN/features/api'
import { monitor } from './zh-CN/features/monitor'
import { audit } from './zh-CN/features/audit'
import { admin } from './zh-CN/features/admin'

export const msg = {
  common,
  status,
  kinds,
  sheet,
  shell,
  showcase,
  home,
  delivery,
  release,
  apps,
  assets,
  config,
  ops,
  api: apiMsg,
  monitor,
  audit,
  admin,
  account,
  auth,
}

export type Messages = typeof msg
