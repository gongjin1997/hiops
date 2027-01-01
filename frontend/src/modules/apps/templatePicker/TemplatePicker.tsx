// 选部署模板：创建堆栈、组合模板成员共用。点“选择”就用它的当前版本，换版本在表单里的版本下拉。
import { useState } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplateListItem, RunGroupSummary } from '@/api/schema'
import type { TemplateChoice } from '../versions/requests'
import { useDeployPage } from '../api'
import M from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  Digits,
  Modal,
  RefreshButton,
  Segmented,
  SearchInput,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates

export function TemplatePicker({
  env,
  selected,
  groups,
  close,
  apply,
}: {
  env: string
  selected?: Pick<TemplateChoice, 'id' | 'kind'>
  groups?: boolean
  close: () => void
  apply: (choice: TemplateChoice) => void
}) {
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [kind, setKind] = useState<TemplateChoice['kind']>(selected?.kind)
  const active = kind === selected?.kind ? selected?.id : undefined
  const query = useDeployPage(env, kind ? 'run-groups' : 'templates', {
    page,
    pageSize,
    q: q || undefined,
  })
  const search = (value: string) => {
    setQ(value.trim())
    setPage(1)
  }
  const columns: Column<DeployTemplateListItem | RunGroupSummary>[] = [
    {
      key: 'name',
      title: T.cols.name,
      ellipsis: true,
      render: (_, t) => <span title={t.name}>{t.name}</span>,
    },
    {
      key: 'version',
      title: M.current,
      width: 128,
      render: (_, t) => <Digits>{t.version}</Digits>,
    },
    {
      key: 'steps',
      title: kind ? M.memberCount : T.cols.steps,
      width: 82,
      align: 'right',
      render: (_, t) => ('memberCount' in t ? t.memberCount : t.stepCount),
    },
    {
      key: 'time',
      title: T.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, t) => <Time value={t.updatedAt} />,
    },
    {
      key: 'ops',
      title: T.cols.actions,
      width: 88,
      render: (_, t) => (
        <Button
          variant="outline"
          size="sm"
          disabled={t.id === active}
          aria-label={M.select + ' ' + t.name}
          onClick={() => apply({ id: t.id, version: t.version, kind, revision: t.revision })}
        >
          {t.id === active ? M.selected : M.select}
        </Button>
      ),
    },
  ]

  return (
    <Modal open title={M.choose} width={800} onClose={close} footer={null}>
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          {groups && (
            <Segmented
              options={[
                { value: 'template', label: M.single },
                { value: 'group', label: M.group },
              ]}
              value={kind ?? 'template'}
              onChange={(value) => {
                setKind(value === 'group' ? 'group' : undefined)
                search('')
              }}
            />
          )}
          <SearchInput
            key={kind ?? 'template'}
            value={q}
            onChange={search}
            placeholder={kind ? M.groupSearch : M.search}
          />
          <RefreshButton refreshing={query.isFetching} onRefresh={() => void query.refetch()} />
        </div>
        <div className="flex h-[clamp(13rem,42vh,28rem)] min-h-0 flex-col">
          <DataTable<DeployTemplateListItem | RunGroupSummary>
            variant="inset"
            density="compact"
            columns={columns}
            rowKey={(t) => t.id}
            query={query}
            data={query.data?.items}
            page={page}
            pageSize={pageSize}
            total={query.data?.total}
            onPageChange={(next, size) => {
              setPage(next)
              setPageSize(size)
            }}
            empty={{ title: kind ? T.groupEmpty : T.empty }}
            noMatch={!!q && { title: kind ? T.groupNoMatch : T.noMatch, onClear: () => search('') }}
          />
        </div>
      </div>
    </Modal>
  )
}
