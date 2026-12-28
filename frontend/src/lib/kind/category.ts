import type { Hue } from './index'

/**
 * 分类标签的颜色。一组取值里每个值固定一种颜色，在哪一页都一样；没写进来的取值是灰的。
 * 颜色帮人在一列里认出同类，不表示好坏，所以“删除”“回滚”也不用红。
 * 一张列表最多两列带颜色，其余的列用灰标签或文字（DESIGN.md「分类色」）。
 */
const action = {
  install: 'blue',
  deploy: 'blue',
  upgrade: 'violet',
  scale_out: 'teal',
  scaleOut: 'teal',
  check: 'olive',
  dialingTest: 'olive',
  rollback: 'ochre',
  retry: 'plum',
  remove: 'slate',
} satisfies Record<string, Hue>

const execution = {
  ops_job: 'teal',
  deploy_stack: 'violet',
  template: 'violet',
  release: 'plum',
  delivery_plan: 'blue',
  delivery_verify: 'olive',
  workflow: 'ochre',
  workflow_run: 'ochre',
  service_check: 'moss',
  container_deploy: 'slate',
} satisfies Record<string, Hue>

const categories = {
  /** 对目标做什么：交付场景、计划里的动作、发布操作 */
  action,
  /** 哪种执行 */
  execution,
  /** 告警从哪里来：和执行种类、对象种类同色 */
  alert: {
    node: 'blue',
    job: execution.ops_job,
    release: execution.release,
    workflow: execution.workflow,
    service_check: execution.service_check,
    api: 'slate',
    uncertain: 'violet',
  },
  /** 部署到什么上 */
  target: { host: 'blue', container: 'teal', k8s: 'teal', database: 'plum', external: 'slate' },
  /** 怎么检查服务 */
  probe: { http: 'blue', tcp: 'teal', process: 'olive', script: 'violet', workload: 'plum' },
  script: { shell: 'moss', python: 'blue' },
  /** 版本里的文件和制品 */
  artifact: {
    package: 'ochre',
    sql: 'plum',
    sql_rollback: 'violet',
    container_manifest: 'teal',
    'docker-image': 'teal',
    'base-image': 'teal',
    image: 'teal',
    config: 'olive',
    template: 'violet',
    archive: 'slate',
  },
  /** 记录里的改动 */
  change: { create: 'moss', import: 'violet', update: 'blue', delete: 'ochre' },
  /** 改的是哪一类参数 */
  param: { global: 'teal', service: 'ochre', spec: 'plum', site_plan: 'blue' },
  /** 服务的层级：M1 先装，M3 最后 */
  tier: { M1: 'violet', M2: 'blue', M3: 'moss' },
  /** 调接口要不要鉴权 */
  auth: { required: 'teal', open: 'ochre' },
  /** 通知发到哪里 */
  channel: { webhook: 'slate', wecom: 'teal', dingtalk: 'blue', feishu: 'violet', smtp: 'ochre' },
  /** 模板从哪里来；自己建的是灰的 */
  source: { version: 'ochre' },
  /** 账号从哪里来；本地账号是灰的 */
  account: { sso: 'violet' },
  /** 菜单给环境用还是给平台用 */
  scope: { platform: 'violet', environment: 'blue' },
  /** 权限级别；只读是灰的 */
  level: { admin: 'violet', operator: 'blue' },
  trigger: { scheduled: 'violet' },
  /** 接口的请求方法 */
  method: { GET: 'blue', POST: 'teal', PUT: 'olive', PATCH: 'moss', DELETE: 'ochre' },
  /** 编排里的一步是什么 */
  flowStep: { deploy: 'plum', delivery_plan: 'blue', checkpoint: 'ochre' },
} satisfies Record<string, Record<string, Hue>>

export type Category = keyof typeof categories

/** 分类标签的颜色：<Tag hue={hueOf('action', r.scenario)}>…</Tag> */
export function hueOf(category: Category, value: string | null | undefined): Hue | undefined {
  const hues: Record<string, Hue> = categories[category]
  return value && Object.hasOwn(hues, value) ? hues[value] : undefined
}
