// Salt 通道（页面设计「执行节点」，对象详情模式）：左栏摘要和分区导航，右栏主控、Minion 归属、受管文件。
// 分区写进地址 nodes/salt/{masters|bindings|files}，左栏分区后面是条数。
import { msg } from '@/i18n'
import {
  ForbiddenState,
  Hint,
  NotFound,
  ObjectSummary,
  PageLoading,
  Panel,
  SectionNav,
  SplitPanel,
} from '@/kit'
import { useNavigation } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { useParams } from '@/lib/router'
import { canInspectHosts, hasNodeAccess } from '../access'
import { useSaltBindings, useSaltFiles, useSaltMasters } from '../api'
import { Bindings } from '../salt/Bindings'
import { Files } from '../salt/Files'
import { Masters } from '../salt/Masters'

const N = msg.assets.nodes
const S = N.salt
const SECTIONS = ['masters', 'bindings', 'files'] as const
type Section = (typeof SECTIONS)[number]

export function SaltPage() {
  const env = useRequiredEnvId()
  const { section } = useParams()
  return SECTIONS.includes(section as Section) ? (
    <SaltChannel key={env} env={env} section={section as Section} />
  ) : (
    <NotFound />
  )
}

function SaltChannel({ env, section }: { env: string; section: Section }) {
  const nav = useNavigation(env)
  const canRead = !nav.error && hasNodeAccess(nav.data, env)
  const masters = useSaltMasters(env, canRead)
  const bindings = useSaltBindings(env, canRead)
  const files = useSaltFiles(env, canRead)
  const base = envHref(env, 'assets/nodes/salt')
  usePageCrumbs([{ label: N.pages.salt, to: `${base}/masters` }, { label: S.sections[section] }])
  if (nav.isLoading) return <PageLoading />
  if (!canRead)
    return (
      <Panel>
        <ForbiddenState />
      </Panel>
    )
  const counts: Record<Section, number | undefined> = {
    masters: masters.data?.length,
    bindings: bindings.data?.length,
    files: files.data?.length,
  }
  // 权限变了就重新开始，不留着没有权限时不该开的表单
  const scope = JSON.stringify([
    hasNodeAccess(nav.data, env, 'node.salt:write'),
    hasNodeAccess(nav.data, env, 'cmdb.asset:read'),
    canInspectHosts(nav.data, env),
  ])
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary kind="salt" name={N.pages.salt} meta={<Hint>{N.saltIntro}</Hint>} />
          <SectionNav
            label={N.pages.salt}
            active={section}
            groups={[
              {
                items: SECTIONS.map((k) => ({
                  key: k,
                  label: S.sections[k],
                  to: `${base}/${k}`,
                  count: counts[k],
                })),
              },
            ]}
          />
        </>
      }
    >
      {section === 'masters' && <Masters key={scope} env={env} />}
      {section === 'bindings' && <Bindings key={scope} env={env} />}
      {section === 'files' && <Files key={scope} env={env} />}
    </SplitPanel>
  )
}
