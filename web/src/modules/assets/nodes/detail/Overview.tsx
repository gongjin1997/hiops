// 概览：这个节点对应哪台主机、跑的是哪个版本，平台在上面装的应用齐不齐。状态、地址、心跳已在左栏。
import { msg } from '@/i18n'
import {
  Bytes,
  CopyText,
  DescriptionList,
  ErrorState,
  Hint,
  KindName,
  Loading,
  Mono,
  Notice,
  PaneSection,
  SectionTitle,
  Status,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { enc } from '@/lib/request/client'
import {
  type AgentNode,
  agentStatus,
  useHosts,
  useManagedNodeFiles,
  useNodeRuntime,
} from '../../api'

const A = msg.assets.nodes.agents
const D = msg.assets.nodes.detail

function StateNote({ node }: { node: AgentNode }) {
  if (node.disabledAt)
    return <Notice type="warning">{D.disabledNote(formatTime(node.disabledAt))}</Notice>
  const status = agentStatus(node)
  if (status === 'offline') return <Notice type="error">{D.offlineNote}</Notice>
  if (status === 'registered') return <Notice type="info">{D.registeredNote}</Notice>
  return null
}

export function Overview({ env, node }: { env: string; node: AgentNode }) {
  const canReadHosts = usePermissions(env).has('cmdb.asset:read')
  const hosts = useHosts(env, canReadHosts)
  const host = hosts.data?.find((h) => h.goNodeId === node.id)
  const runtime = useNodeRuntime(env, node.id)
  // 运行信息只认最近几分钟的上报，停了一阵的节点用列表里记下的最后一次版本
  const version = runtime.data?.version || node.agentVersion
  return (
    <PaneSection>
      <StateNote node={node} />
      <SectionTitle>{D.basic}</SectionTitle>
      <DescriptionList
        columns={2}
        items={[
          canReadHosts && {
            label: D.host,
            value: host ? (
              <KindName kind="host" to={envHref(env, `assets/hosts/${enc(host.id)}`)}>
                {host.hostName}
              </KindName>
            ) : (
              hosts.isSuccess && <Hint>{D.noHost}</Hint>
            ),
          },
          { label: A.cols.target, value: node.environment || A.noTarget },
          {
            label: A.cols.version,
            value: version ? <Mono>{version}</Mono> : <Hint>{D.noVersion}</Hint>,
          },
          {
            label: D.revision,
            value: runtime.data?.revision ? (
              <CopyText value={runtime.data.revision} />
            ) : (
              <Hint>{D.noVersion}</Hint>
            ),
          },
        ]}
      />
      <SectionTitle>{D.files}</SectionTitle>
      <ManagedFiles env={env} node={node} />
    </PaneSection>
  )
}

function ManagedFiles({ env, node }: { env: string; node: AgentNode }) {
  const files = useManagedNodeFiles(env, node.id)
  if (files.isLoading) return <Loading />
  if (files.error)
    return <ErrorState compact error={files.error} onRetry={() => void files.refetch()} />
  if (!files.data?.reported) return <Hint>{D.filesStale}</Hint>
  if (!files.data.files.length) return <Hint>{D.filesNone}</Hint>
  return files.data.files.map((f) => (
    <DescriptionList
      key={`${f.application}:${f.environment}`}
      columns={3}
      items={[
        {
          label: `${f.application} · ${f.environment}`,
          value: <Status domain="managedFile" value={f.status} />,
        },
        f.status === 'present' && { label: D.artifact, value: <Bytes value={f.artifactBytes} /> },
        f.status === 'present' && {
          label: D.config,
          value: <Bytes value={f.configurationBytes ?? 0} />,
        },
      ]}
    />
  ))
}
