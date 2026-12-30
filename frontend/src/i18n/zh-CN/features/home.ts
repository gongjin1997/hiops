// 运维总览文案（页面设计「运维总览」、A02）。
import { countParts } from '../counts'

export const home = {
  stats: {
    runningProjects: '进行中的工程',
    projectsSub: (total: number) => `共 ${total} 个`,
    checkpointSub: (checkpoint: number, expired: number, other: number) =>
      countParts(['等待确认', checkpoint], ['预检过期', expired], ['其他', other]),
    attentionSub: (manifest: number, removal: number, other: number) =>
      countParts(['清单', manifest], ['下线', removal], ['其他', other]),
    focusSub: (runs: number, checks: number, alerts: number) =>
      countParts(['异常执行', runs], ['预检', checks], ['告警', alerts]) || '没有要处理的',
    failed7d: '近 7 天失败执行',
    failedCompare: (delta: number) =>
      delta > 0
        ? `较前 7 天增加 ${delta} 次`
        : delta < 0
          ? `较前 7 天减少 ${Math.abs(delta)} 次`
          : '与前 7 天持平',
    abnormalHosts: '异常主机',
    hostsBad: (err: number, warn: number) => countParts(['失联', err], ['告警', warn]),
    hostsAll: (total: number) => `共 ${total} 台`,
    unitItem: '项',
    unitCount: '次',
    unitHost: '台',
    unitProject: '个',
  },
  attention: {
    titleMine: '待我处理',
    titleReadOnly: '需要关注',
    viewAll: '查看全部',
    handle: '去处理',
    view: '查看',
    kindExecution: '待核对执行',
    kindManual: '需人工处理',
    kindPrecheck: '预检未通过',
    precheckTitle: (product: string, failed: number) => `${product}（${failed} 项未通过）`,
    emptyTitle: '当前没有需要处理的事项',
    emptyDesc: '执行、预检、告警及有权处理的清单与下线事项会汇总在这里。',
    removalTitle: (service: string, host: string, project: string) =>
      `${service} · ${host} · ${project}`,
    manifests: '待确认清单',
    removals: '待确认下线',
    runs: '异常执行',
    prechecks: '失败预检',
    incidents: '开放告警',
    more: '加载更多',
    outdated: '事项状态或权限已变化，已重新读取列表。',
    loadError: '部分事项读取失败，请重试。',
    invalid: '待办数据与当前环境不符，请刷新重试。',
    openError: '暂时无法核实事项状态，请稍后重试。',
    all: (n: number) => `共 ${n} 项`,
  },
  projects: {
    title: '最近的工程',
    viewAll: '查看全部',
    create: '新建工程',
    cols: {
      name: '工程名称',
      scenario: '场景',
      stage: '阶段',
      status: '状态',
      updatedAt: '更新时间',
    },
    emptyTitle: '还没有交付工程',
    emptyDesc: '从产品版本创建全量部署、补丁升级、扩容或调测工程。',
  },
  trend: {
    title: '近 14 天执行次数',
    summary: (total: number, done: number) => `共 ${total} 次，成功 ${done} 次`,
    aria: '近 14 天执行次数趋势',
    failed: '失败',
    others: '其余',
    emptyTitle: '近 14 天没有执行记录',
  },
  nodes: {
    title: '节点健康',
    sub: (total: number | string) => `${total} 台，按业务节点分组`,
    viewAll: '查看全部',
    addHost: '添加主机',
    ungrouped: '未归入',
    hint: '点击格子查看主机详情',
    badLabel: '失联',
    warnLabel: '告警',
    states: {
      ok: '正常',
      warn: '告警',
      err: '失联',
      idle: '未接入',
    } as Record<string, string>,
    whyOk: 'hiops-agent 在线，没有未恢复的告警',
    whyWarn: 'hiops-agent 在线，有未恢复的告警',
    whyErr: 'hiops-agent 离线',
    whyIdle: '没有接入 hiops-agent',
    emptyTitle: '还没有纳管主机',
    emptyDesc: '添加主机并接入执行节点后，此处将以蜂窝图展示全环境节点健康。',
    aria: '环境节点健康蜂窝图',
  },
}
