// 服务目录 › 现网实例 › 读集群规格（页面设计「服务目录」，P6-04）：直接向本环境登记的容器集群读一个工作负载，
// 和现网台账记录的副本数、镜像、规格对照。只读，不改集群也不改台账。
import { useState, type ReactNode } from 'react'

import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import {
  readLiveWorkload,
  type LiveInventoryEntry,
  type LiveWorkloadSpec,
  type WorkloadKind,
} from '../api'
import { DescriptionList, Form, FormModal, Input, Mono, Notice, Segmented, StatusTag } from '@/kit'

const L = msg.delivery.catalog.live
const KINDS: WorkloadKind[] = ['Deployment', 'StatefulSet']

type Values = { name: string; kind: WorkloadKind; namespace?: string }

/** 台账里容器实例的目标是“container:服务名”，集群里的工作负载默认与服务同名（与服务检查的取法一致）。 */
export const defaultWorkload = (entry: LiveInventoryEntry) =>
  entry.targetKey.startsWith('container:')
    ? entry.targetKey.slice('container:'.length)
    : entry.serviceName

function compared(live: ReactNode, cluster: string, ledger: string | undefined) {
  if (ledger === undefined) return live
  return (
    <div className="flex flex-col items-start gap-1">
      {live}
      <div className="flex flex-wrap items-center gap-2">
        <span>{L.ledger(ledger || msg.common.empty)}</span>
        <StatusTag tone={cluster === ledger ? 'success' : 'warning'}>
          {cluster === ledger ? L.same : L.differs}
        </StatusTag>
      </div>
    </div>
  )
}

function Result({ live, entry }: { live: LiveWorkloadSpec; entry: LiveInventoryEntry }) {
  const spec = (live.runningSpec ?? {}) as Record<string, string | undefined>
  const ledger = entry.runningSpec ?? {}
  const pair = (a?: string, b?: string) => L.pair(a || msg.common.empty, b || msg.common.empty)
  const known = (...keys: string[]) => keys.some((key) => ledger[key] !== undefined)
  const desired = live.desiredReplicas ?? 0
  return (
    <DescriptionList
      columns={1}
      layout="horizontal"
      items={[
        {
          label: L.workload,
          value: <Mono>{[live.kind, live.namespace, live.name].join('/')}</Mono>,
        },
        {
          label: L.replicas,
          value: compared(
            L.replicasValue(live.readyReplicas ?? 0, desired),
            String(desired),
            String(entry.runningReplicas),
          ),
        },
        {
          label: L.images,
          value: compared(
            <div className="flex flex-col gap-0.5">
              {(live.images ?? []).map((image) => (
                <Mono key={image}>{image}</Mono>
              ))}
            </div>,
            spec.image ?? '',
            known('image') ? ledger.image : undefined,
          ),
        },
        {
          label: L.cpu,
          value: compared(
            pair(spec.cpu, spec.cpuLimit),
            pair(spec.cpu, spec.cpuLimit),
            known('cpu', 'cpuLimit') ? pair(ledger.cpu, ledger.cpuLimit) : undefined,
          ),
        },
        {
          label: L.memory,
          value: compared(
            pair(spec.memory, spec.memoryLimit),
            pair(spec.memory, spec.memoryLimit),
            known('memory', 'memoryLimit') ? pair(ledger.memory, ledger.memoryLimit) : undefined,
          ),
        },
      ]}
    />
  )
}

export function LiveSpecModal({
  env,
  entry,
  onClose,
}: {
  env: string
  entry: LiveInventoryEntry
  onClose: () => void
}) {
  const [form] = Form.useForm<Values>()
  const [live, setLive] = useState<LiveWorkloadSpec>()
  const read = useAction(
    (v: Values) => readLiveWorkload(env, v.name.trim(), v.kind, v.namespace?.trim()),
    {
      form,
      errorToast: false,
      onSuccess: setLive,
    },
  )
  const failure =
    read.error && !(isApiError(read.error) && read.error.fieldErrors.length)
      ? errorText(read.error)
      : undefined
  return (
    <FormModal
      open
      width={800}
      title={L.title(entry.serviceName)}
      submitText={L.read}
      submitting={read.isPending}
      onClose={onClose}
      error={failure}
      onSubmit={() =>
        void form.validateFields().then((v) => {
          setLive(undefined)
          read.mutate(v)
        })
      }
    >
      <div className="flex flex-col gap-4">
        <Notice type="info">{L.intro}</Notice>
        <Form
          form={form}
          initialValues={{ name: defaultWorkload(entry), kind: 'Deployment', namespace: '' }}
          onValuesChange={() => setLive(undefined)}
        >
          <div className="grid grid-cols-[minmax(0,2fr)_auto_minmax(0,1.5fr)] gap-x-4">
            <Form.Item
              name="name"
              label={L.name}
              rules={[{ required: true, whitespace: true, message: L.nameRequired }]}
            >
              <Input maxLength={253} />
            </Form.Item>
            <Form.Item name="kind" label={L.kind}>
              <Segmented options={KINDS} />
            </Form.Item>
            <Form.Item name="namespace" label={L.namespace} extra={L.namespaceHint}>
              <Input maxLength={63} />
            </Form.Item>
          </div>
        </Form>
        {live && <Result live={live} entry={entry} />}
      </div>
    </FormModal>
  )
}
