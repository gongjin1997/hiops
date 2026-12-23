import { useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { msg } from '@/i18n'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Form,
  FormDrawer,
  FormModal,
  Hint,
  Input,
  LOADED,
  Mono,
  Notice,
  PageLoading,
  StatusDot,
  Time,
} from '@/kit'
import type { Access } from './access'
import { reason } from './access'
import { Checks } from './Checks'
import { FileFacts } from './DispatchDrawer'
import { InvalidJob, stamp, terminal, validJobId, type Job, type Receipt } from './jobs'
import { readJob } from './requests'
import M from './messages.json'

export function JobLookup({ close, open }: { close: () => void; open: (id: string) => void }) {
  const [form] = Form.useForm<{ jobId: string }>()
  return (
    <FormModal open title={M.lookup} onClose={close} onSubmit={form.submit} submitText={M.lookupGo}>
      <Form form={form} onFinish={(v) => open(v.jobId.trim())}>
        <Form.Item
          name="jobId"
          label={M.id}
          rules={[
            {
              validator: (_, v?: string) =>
                validJobId(v?.trim() ?? '')
                  ? Promise.resolve()
                  : Promise.reject(new Error(M.invalidId)),
            },
          ]}
        >
          <Input spellCheck={false} autoComplete="off" />
        </Form.Item>
      </Form>
    </FormModal>
  )
}

const B = msg.assets.nodes.salt.bindings
function ReceiptTable({ job, access }: { job: Job; access: Access }) {
  const [asset, focus] = useState<string>()
  const row =
    job.items.find((i) => i.assetId === asset) ??
    (job.items.length === 1 ? job.items[0] : undefined)
  const count = job.items.filter(terminal).length
  const columns: Column<Receipt>[] = [
    { key: 'host', title: B.host, render: (_, r) => <span title={r.assetId}>{r.hostName}</span> },
    { key: 'ip', title: B.cols.ip, render: (_, r) => <Mono>{r.hostIp}</Mono> },
    { key: 'master', title: B.master, width: 88, render: (_, r) => '#' + r.masterId },
    { key: 'minion', title: B.minion, render: (_, r) => r.minionId },
    {
      key: 'backup',
      title: M.backupResult,
      width: 113,
      render: (_, r) => M.backups[r.backupStatus],
    },
    {
      key: 'state',
      title: M.details,
      width: 142,
      render: (_, r) => (
        <StatusDot
          tone={
            r.state === 'failed'
              ? 'error'
              : r.state === 'succeeded'
                ? 'success'
                : r.state === 'unknown'
                  ? 'warning'
                  : 'neutral'
          }
        >
          {M.states[r.state]}
        </StatusDot>
      ),
    },
    {
      key: 'ops',
      title: B.cols.actions,
      width: 76,
      render: (_, r) => (
        <Button variant="link" onClick={() => focus(r.assetId)}>
          {M.view}
        </Button>
      ),
    },
  ]
  return (
    <>
      <div className="flex flex-wrap items-center gap-3" role="status">
        <strong>{M.summary[job.status]}</strong>
        <span>
          {M.progress} {count} / {job.items.length} {M.unit}
        </span>
        <Time value={job.createdAt} />
        <Hint>{job.backup ? M.withBackup : M.withoutBackup}</Hint>
      </div>
      <FileFacts file={job} digest={job.items[0].sha256} />
      {job.status === 'pending' && <Hint>{M.pending}</Hint>}
      {job.status === 'unknown' && <Notice type="warning">{M.unverified}</Notice>}
      <DataTable
        variant="inset"
        ariaLabel={M.details}
        noFoot
        columns={columns}
        data={job.items}
        rowKey={(r) => r.assetId}
        query={LOADED}
        empty={{ title: M.wrongJob }}
      />
      {row && (
        <DescriptionList
          columns={2}
          items={[
            { label: M.asset, value: <CopyText value={row.assetId} /> },
            { label: M.rule, value: <CopyText value={row.ruleVersion} /> },
            {
              label: M.backupPath,
              value: <Mono>{row.backupPath || msg.common.empty}</Mono>,
              span: 2,
            },
            {
              label: M.backupHash,
              value: <Mono>{row.backupSha256 || msg.common.empty}</Mono>,
              span: 2,
            },
          ]}
        />
      )}
      {row && terminal(row) && access.canInspect && (
        <Checks
          key={row.assetId}
          access={access}
          jobId={job.jobId}
          selected={[{ ...row, masterIp: '', updatedAt: '' }]}
          rule={{ ...row, source: job.source, destination: job.destination }}
          label={M.check}
        />
      )}
    </>
  )
}

export function JobDrawer({
  access,
  id,
  initial,
  close,
}: {
  access: Access
  id: string
  initial?: Job
  close: () => void
}) {
  const expected = useRef(initial ? stamp(initial.items, initial.backup, initial) : undefined)
  const valid = validJobId(id)
  const { env, current } = access
  const query = useQuery({
    queryKey: [env, 'assets', 'saltJob', access.actor, id],
    queryFn: async ({ signal }) => {
      const job = await readJob({ env, signal, current }, id, expected.current)
      if (!current() || signal.aborted) throw new InvalidJob(M.noPermission)
      expected.current ??= stamp(job.items, job.backup, job)
      return job
    },
    enabled: valid,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: (q) =>
      q.state.status === 'success' && q.state.data?.status === 'pending' ? 2000 : false,
  })
  const error = !valid
    ? M.invalidId
    : query.error instanceof InvalidJob
      ? query.error.message
      : query.error
        ? reason(query.error)
        : undefined
  return (
    <FormDrawer open size={960} readOnly title={M.jobTitle} onClose={close} onSubmit={close}>
      <div className="flex flex-col gap-4">
        {valid && (
          <div className="flex flex-wrap items-center gap-3">
            <strong>{M.id}</strong>
            <CopyText value={id} display={id} />
            <Button
              variant="outline"
              size="sm"
              loading={query.isFetching}
              onClick={() => void query.refetch()}
            >
              {M.refresh}
            </Button>
          </div>
        )}
        {error ? (
          <Notice type="error">{error}</Notice>
        ) : !query.data ? (
          <>
            {initial && <Notice>{M.queued}</Notice>}
            <PageLoading />
          </>
        ) : (
          <ReceiptTable job={query.data} access={access} />
        )}
      </div>
    </FormDrawer>
  )
}
