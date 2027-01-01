import type { Hue } from './index'

/**
 * 分类标签的颜色。一组取值里每个值固定一种颜色，在哪一页都一样；没写进来的取值是灰的。
 * 颜色帮人在一列里认出同类，不表示好坏，所以“删除”“回滚”也不用红。
 * 一张列表只给一列上色，其余的列写文字；整列几乎都一样的也写文字，只标出不一样的（DESIGN.md「分类色」）。
 */
const categories = {
  /** 对目标做什么：交付场景、计划里的动作、发布操作 */
  action: {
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
  },
  /** 哪种执行 */
  execution: {
    ops_job: 'teal',
    deploy_stack: 'violet',
    template: 'violet',
    release: 'slate',
    delivery_plan: 'blue',
    delivery_verify: 'olive',
    workflow_run: 'ochre',
  },
  /** 告警从哪里来：和执行种类、对象种类同色 */
  alert: {
    node: 'blue',
    job: 'teal',
    release: 'slate',
    workflow: 'ochre',
    service_check: 'moss',
    api: 'plum',
    uncertain: 'violet',
  },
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
  /** 改的是哪一类参数 */
  param: { global: 'teal', service: 'ochre', spec: 'plum', site_plan: 'blue' },
  /** 服务的层级：M1 先装，M3 最后 */
  tier: { M1: 'violet', M2: 'blue', M3: 'moss' },
  /** 调接口要不要鉴权 */
  auth: { required: 'teal', open: 'ochre' },
  /** 通知发到哪里 */
  channel: { webhook: 'slate', wecom: 'teal', dingtalk: 'blue', feishu: 'violet', smtp: 'ochre' },
  /** 模板从哪里来；自己建的只写文字 */
  source: { version: 'ochre' },
  /** 菜单给环境用还是给平台用；环境内的只写文字 */
  scope: { platform: 'violet' },
  /** 权限级别；只读的只写文字 */
  level: { platform: 'violet', manage: 'violet', operate: 'blue' },
  trigger: { scheduled: 'violet' },
  /** 接口的请求方法 */
  method: { GET: 'blue', POST: 'teal', PUT: 'olive', PATCH: 'moss', DELETE: 'ochre' },
  /** 编排里的一步是什么 */
  flowStep: { foundation: 'teal', deploy: 'slate', wait_acceptance: 'blue', checkpoint: 'ochre' },
} satisfies Record<string, Record<string, Hue>>

export type Category = keyof typeof categories

/** 分类标签的颜色：<Tag hue={hueOf('action', r.scenario)}>…</Tag> */
export function hueOf(category: Category, value: string | null | undefined): Hue | undefined {
  const hues = (categories as Record<Category, Record<string, Hue>>)[category]
  return value && Object.hasOwn(hues, value) ? hues[value] : undefined
}
