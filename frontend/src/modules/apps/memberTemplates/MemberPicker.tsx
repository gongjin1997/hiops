import { hasUnsupportedType } from '../stepInputs'
import { useState } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplate } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import { hasRevision, useDetail, useVersions, validVersion } from '../versions/requests'
import { selectable, useCandidates } from './candidates'
import type { DraftMember } from './draft'
import M from './messages.json'
import s from './memberTemplates.module.css'
import { Button, type Column, DataTable, ErrorState, Modal, Mono, Notice, SearchInput } from '@/kit'

interface Props {
  env: string
  member: DraftMember
  cancel: () => void
  confirm: (selected: DeployTemplate) => void
}

type Choice = { row: DeployTemplate; version: string; revision?: string }

export function MemberPicker({ env, member, cancel, confirm }: Props) {
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [choice, setChoice] = useState<Choice>()
  const query = useCandidates(env, page, pageSize, q)
  const data = query.isSuccess ? query.data : undefined
  const row = choice?.row
  const versions = useVersions(env, row?.id)
  const visible = data?.items.find((t) => t.id === row?.id)
  const selected = versions.data?.items.find((item) => item.version === choice?.version)
  // 旧选择只认原版本。版本表或修订变化时请用户重选，不回退到当前版。
  const eligible =
    row &&
    selected &&
    !versions.isFetching &&
    !versions.isError &&
    typeof selected.version === 'string' &&
    validVersion(selected.version) &&
    hasRevision(selected.revision) &&
    versions.data?.currentVersion === row.version &&
    versions.data.revision === row.revision &&
    (!choice?.revision || selected.revision === choice.revision)
  const detail = useDetail(env, eligible ? row.id : undefined, {
    version: selected?.version,
    revision: selected?.revision,
  })
  const ready =
    eligible &&
    data &&
    !query.isFetching &&
    (!visible || (visible.version === row.version && visible.revision === row.revision)) &&
    detail.isSuccess &&
    !detail.isFetching &&
    !hasUnsupportedType(detail.data.steps)
  const choose = (item: DeployTemplate) => {
    if (choice?.row.id === item.id && choice.row.revision === item.revision) return
    const prior = member.templateId === item.id && member.templateVersion
    setChoice({
      row: item,
      version: prior || item.version,
      revision: prior ? member.revision : item.revision,
    })
  }
  const reset = (next = '') => {
    setQ(next.trim())
    setPage(1)
  }
  const columns: Column<DeployTemplate>[] = [
    {
      key: 'name',
      title: msg.apps.templates.cols.name,
      render: (_, t) => <span title={t.name}>{t.name}</span>,
    },
    { key: 'version', title: M.current, width: 156, render: (_, t) => <Mono>{t.version}</Mono> },
    {
      key: 'ops',
      width: 100,
      title: msg.apps.templates.cols.actions,
      render: (_, t) => (
        <Button
          variant="outline"
          size="sm"
          disabled={!selectable(t) || query.isFetching}
          onClick={() => choose(t)}
          title={selectable(t) ? undefined : M.unavailable}
          aria-pressed={visible === t}
        >
          {visible === t ? M.selected : M.select}
        </Button>
      ),
    },
  ]

  return (
    <Modal
      open
      title={M.title}
      width={744}
      onClose={cancel}
      cancelText={msg.common.cancel}
      okText={M.apply}
      okDisabled={!ready}
      onOk={() => {
        if (ready) confirm(detail.data)
      }}
    >
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SearchInput value={q} onChange={reset} placeholder={M.search} />
          <Button variant="outline" onClick={() => void query.refetch()} loading={query.isFetching}>
            {msg.common.refresh}
          </Button>
        </div>
        {data && data.total === undefined && (
          <Notice
            action={
              page > 1 && (
                <Button variant="outline" size="sm" onClick={() => reset(q)}>
                  {M.first}
                </Button>
              )
            }
          >
            {M.limited}
          </Notice>
        )}
        <div className={s.list}>
          <DataTable
            variant="inset"
            key={JSON.stringify([page, pageSize, q])}
            columns={columns}
            rowKey={(t) => t.id}
            query={query}
            data={data?.items}
            page={page}
            pageSize={pageSize}
            total={data?.total}
            noFoot={data?.total === undefined}
            density="compact"
            onPageChange={(p, size) => {
              setPage(p)
              setPageSize(size)
            }}
            empty={{
              title: M.none,
              action: page > 1 && (
                <Button variant="outline" onClick={() => reset(q)}>
                  {M.first}
                </Button>
              ),
            }}
            noMatch={!!q && { title: M.noMatch, onClear: () => reset() }}
          />
        </div>
        {!choice ? (
          <span className="text-13 text-muted-foreground">{M.hint}</span>
        ) : (
          <div className={s.selection}>
            <span className={s.name} title={choice.row.name}>
              {choice.row.name}
            </span>
            <VersionSelect
              list={versions}
              version={choice.version}
              label={M.version}
              onChange={(version) =>
                setChoice({
                  row: choice.row,
                  version,
                  revision: versions.data?.items.find((v) => v.version === version)?.revision,
                })
              }
            />
            <span role="status" className="text-13 text-muted-foreground">
              {ready
                ? M.confirmed
                : query.isFetching || versions.isFetching || detail.isFetching
                  ? M.loading
                  : M.changed}
            </span>
          </div>
        )}
        {row && versions.error && (
          <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
        )}
        {eligible && detail.error && (
          <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
        )}
      </div>
    </Modal>
  )
}
