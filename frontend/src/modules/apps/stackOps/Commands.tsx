import type { StackCommandJobTarget, StackOpsView } from '@/api/schema'
import { useState } from 'react'

import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { msg } from '@/i18n'
import { runStackCommand, useStackCommandJob } from './requests'
import L from './messages.json'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Digits,
  Field,
  FormModal,
  Hint,
  Input,
  SectionTitle,
  Select,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

type Job = { name: string; id: string }

export function Commands({
  env,
  view,
  onChanged,
}: {
  env: string
  view: StackOpsView
  /** 执行被拒时重读：堆栈成员或命令配置可能已经变了 */
  onChanged: () => Promise<unknown>
}) {
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const [job, setJob] = useState<Job>()
  const [asking, setAsking] = useState(false)
  const canRead = perms.has('ops.record:read')
  const hosts = view.members.map((m) => m.hostName).join(L.sep)
  const run = useAction(
    (name: string) =>
      runStackCommand(env, view.stackId, name, {
        expectedBinding: view.commandBinding ?? '',
        confirmEnvironment: prod.confirmEnvironment,
      }),
    { onSuccess: (result, name) => setJob({ name, id: result.jobId }) },
  )
  const start = async (name: string) => {
    const ok = await confirm({
      title: L.runConfirm.replace('{name}', name),
      content: L.runTargets.replace('{n}', String(view.members.length)).replace('{hosts}', hosts),
      okText: L.run.replace('{name}', name),
      ...prod.confirmProps,
    })
    if (ok) run.mutate(name, { onError: () => void onChanged() })
  }
  return (
    <>
      <SectionTitle
        extra={
          canRead && (
            <Button variant="outline" size="sm" onClick={() => setAsking(true)}>
              {L.lookup}
            </Button>
          )
        }
      >
        {L.commands}
      </SectionTitle>
      {view.commandBinding && (
        <Hint>
          {L.targets.replace('{n}', String(view.members.length)).replace('{hosts}', hosts)}
        </Hint>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {view.commands.map(({ commandName: name, scriptStatus }) => (
          <Button
            key={name}
            variant="outline"
            disabled={
              !perms.has('deploy.stackops:execute') ||
              !view.commandBinding ||
              scriptStatus !== 'approved' ||
              run.isPending
            }
            loading={run.isPending && run.variables === name}
            title={scriptStatus === 'approved' ? undefined : L.unregistered}
            onClick={() => void start(name)}
          >
            {L.run.replace('{name}', name)}
          </Button>
        ))}
      </div>
      {job && (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <strong>{L.jobTitle}</strong>
            <span>{job.name}</span>
            <Hint>{L.job}</Hint>
            <CopyText value={job.id} head={32} />
          </div>
          {canRead ? (
            <JobResult key={job.id} env={env} stackId={view.stackId} job={job} />
          ) : (
            <Hint>{L.jobDenied}</Hint>
          )}
        </>
      )}
      {asking && (
        <Lookup
          names={view.commands.map((c) => c.commandName)}
          onClose={() => setAsking(false)}
          onPick={(picked) => {
            setJob(picked)
            setAsking(false)
          }}
        />
      )}
    </>
  )
}

function Lookup({
  names,
  onClose,
  onPick,
}: {
  names: string[]
  onClose: () => void
  onPick: (job: Job) => void
}) {
  const [name, setName] = useState(names[0])
  const [id, setId] = useState('')
  const [tried, setTried] = useState(false)
  return (
    <FormModal
      open
      title={L.lookup}
      submitText={L.query}
      onClose={onClose}
      onSubmit={() => (id.trim() ? onPick({ name, id: id.trim() }) : setTried(true))}
    >
      <div className="flex flex-col gap-4">
        <Field label={L.commands} required>
          <Select value={name} onChange={setName} options={names.map((value) => ({ value }))} />
        </Field>
        <Field
          label={L.job}
          required
          error={tried && !id.trim() ? msg.common.fieldRequired(L.job) : undefined}
        >
          <Input autoComplete="off" value={id} onChange={(e) => setId(e.target.value)} />
        </Field>
      </div>
    </FormModal>
  )
}

const targetColumns: Column<StackCommandJobTarget>[] = [
  { key: 'host', title: L.member, dataIndex: 'hostName', width: 200 },
  {
    key: 'status',
    title: L.state,
    width: 92,
    render: (_, r) => <Status domain="stackCommandJob" value={r.status} />,
  },
  {
    key: 'exit',
    title: L.exit,
    width: 72,
    align: 'right',
    render: (_, r) => (r.exitCode === undefined ? msg.common.empty : <Digits>{r.exitCode}</Digits>),
  },
  {
    key: 'at',
    title: L.finished,
    width: TIME_WIDTH,
    render: (_, r) => <Time value={r.finishedAt} />,
  },
  { key: 'diagnostic', title: L.diagnostic, dataIndex: 'diagnostic' },
]

function JobResult({ env, stackId, job }: { env: string; stackId: string; job: Job }) {
  const read = useStackCommandJob(env, stackId, job.name, job.id)
  return (
    <>
      {read.data && (
        <DescriptionList
          columns={2}
          items={[
            {
              label: L.state,
              value: <Status domain="stackCommandJob" value={read.data.status} />,
            },
            { label: L.finished, value: <Time value={read.data.finishedAt} /> },
          ]}
        />
      )}
      <DataTable
        variant="inset"
        noFoot
        columns={targetColumns}
        data={read.data?.targets}
        rowKey={(r) => r.targetId}
        query={read}
        empty={{ title: L.noMembers }}
      />
    </>
  )
}
