// 进程管理（页面设计「进程管理」，列表模式）：登记进程，看它在每台主机上有没有运行。
import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { useSheet } from '@/domain/Sheet/useSheet'
import {
  DefinitionPage,
  type DefinitionScope,
  useDefinitionEditor,
} from '../definitions/DefinitionPage'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  type Column,
  DataTable,
  Drawer,
  Hint,
  KindIcon,
  Mono,
  NameLink,
  Status,
  StatusDot,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { envHref } from '@/lib/env'
import { useLastPage, useListState } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { statusOf, statusOptions } from '@/lib/status'
import { assetKeys, deleteProcess, type ProcessDef, type ProcessHost, useProcesses } from '../api'
import { ProcessEditor } from '../definitions/ProcessEditor'

const P = msg.assets.processes
const SHEET = { path: '/cmdb/processes', label: P.sheet }
/** 最要紧的排前面 */
const STATES: ProcessHost['state'][] = ['missing', 'running', 'unknown']

export function ProcessesPage() {
  return <DefinitionPage permission="cmdb.asset:write" page={Processes} />
}

function Processes(scope: DefinitionScope) {
  const { env, canWrite } = scope
  const client = useQueryClient()
  const list = useListState({ filterKeys: ['state'] })
  const [viewing, setViewing] = useState<string>()
  const { state } = list.filters
  const filter = { q: list.q, 'filter[state]': state }
  const query = useProcesses(env, {
    ...filter,
    page: list.page,
    pageSize: list.pageSize,
    sort: list.sorting.value,
  })
  useLastPage(list, query.data?.total)

  const sheet = useSheet({
    env,
    source: { ...SHEET, filter },
    unit: P.unit,
    canImport: canWrite,
    onDone: () => void client.invalidateQueries({ queryKey: assetKeys.processes(env) }),
  })

  const { actions, create, editor } = useDefinitionEditor<ProcessDef>(scope, {
    labels: P,
    remove: deleteProcess,
    invalidate: assetKeys.processes(env),
  })

  const columns: Column<ProcessDef>[] = [
    {
      key: 'name',
      sort: 'name',
      title: P.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <NameLink icon={<KindIcon kind="process" />} onClick={() => setViewing(r.id)}>
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'process',
      title: P.cols.process,
      width: 160,
      ellipsis: true,
      render: (_, r) => (r.processName ? <Mono>{r.processName}</Mono> : msg.common.empty),
    },
    {
      key: 'port',
      sort: 'port',
      optional: true,
      title: P.cols.port,
      width: 88,
      align: 'right',
      render: (_, r) => r.port || msg.common.empty,
    },
    {
      key: 'dir',
      title: P.cols.dir,
      showFrom: 1180,
      ellipsis: true,
      render: (_, r) => (r.workDir ? <Mono>{r.workDir}</Mono> : msg.common.empty),
    },
    {
      key: 'hosts',
      title: P.cols.hosts,
      width: 260,
      render: (_, r) =>
        r.hosts.length ? (
          <span className="flex flex-wrap gap-x-3">
            {STATES.map((value) => {
              const n = r.hosts.filter((h) => h.state === value).length
              const { tone, label } = statusOf('process', value)
              return (
                n > 0 && (
                  <StatusDot key={value} tone={tone}>
                    {label} <span className="tabular-nums">{n}</span>
                  </StatusDot>
                )
              )
            })}
          </span>
        ) : (
          <Hint>{P.noHosts}</Hint>
        ),
    },
    {
      key: 'updated',
      sort: '-updatedAt',
      title: P.cols.updated,
      width: TIME_WIDTH,
      showFrom: 960,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (actions) columns.push(actions)

  return (
    <>
      <DataTable<ProcessDef>
        id="assets.processes"
        columns={columns}
        data={query.data?.items}
        total={query.data?.total}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        sort={{ ...list.sorting, initial: 'name' }}
        rowKey={(r) => r.id}
        query={query}
        empty={{ title: P.empty, description: P.emptyDesc }}
        noMatch={list.filtered && { title: P.noMatch, onClear: list.reset }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: P.search },
          filters: [
            {
              key: 'state',
              label: P.state,
              value: state,
              onChange: (v) => list.setFilter('state', v),
              options: statusOptions('process'),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: (
            <ActionMenu items={sheet.menu(list.filtered && !query.data?.total ? [] : undefined)}>
              <Button variant="outline">
                {msg.common.more}
                <ChevronDown aria-hidden />
              </Button>
            </ActionMenu>
          ),
          create,
        }}
      />
      {editor && <ProcessEditor {...editor} />}
      {viewing && (
        <ProcessHosts env={env} query={query} id={viewing} onClose={() => setViewing(undefined)} />
      )}
      {sheet.dialog}
    </>
  )
}

function ProcessHosts({
  env,
  query,
  id,
  onClose,
}: {
  env: string
  query: ReturnType<typeof useProcesses>
  id: string
  onClose: () => void
}) {
  const process = query.data?.items?.find((p) => p.id === id)
  const C = P.hostCols
  return (
    <Drawer open size={720} title={P.hostsTitle(process?.name ?? '')} onClose={onClose}>
      <div className="flex flex-col gap-3">
        <Hint>{P.hostsNote}</Hint>
        <DataTable<ProcessHost>
          variant="inset"
          noFoot
          rowKey={(r) => r.id}
          columns={[
            {
              key: 'host',
              title: C.host,
              render: (_, r) => (
                <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}/processes`)}>
                  {r.hostName}
                </NameLink>
              ),
            },
            { key: 'ip', title: C.ip, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
            {
              key: 'state',
              title: C.state,
              width: 116,
              render: (_, r) => <Status domain="process" value={r.state} />,
            },
            {
              key: 'seen',
              title: C.seen,
              width: TIME_WIDTH,
              render: (_, r) => (r.observedAt ? <Time value={r.observedAt} /> : msg.common.empty),
            },
          ]}
          data={process?.hosts}
          query={query}
          empty={{ title: P.noHosts }}
        />
      </div>
    </Drawer>
  )
}
