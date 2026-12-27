import { hasUnsupportedType } from '../stepInputs'
import { useState } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplate } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import { hasRevision, useAppId, useDetail, useVersions, validVersion } from '../versions/requests'
import L from '../versions/messages.json'
import { inScope, useStackTemplates, type StackChoice } from './requests'
import M from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  FormDrawer,
  Mono,
  Notice,
  RefreshButton,
  SearchInput,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates
type Props = {
  env: string
  id: string
  version?: string
  manual: boolean
  bound: ReturnType<typeof useVersions>
  close: () => void
  apply: (choice: StackChoice) => void
}

export function StackTemplateDrawer({ env, id, version, manual, bound, close, apply }: Props) {
  const app = useAppId(env)
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [choice, setChoice] = useState<{ item: DeployTemplate; version?: string }>()
  const query = useStackTemplates(env, page, pageSize, q)
  const data = query.isSuccess ? query.data : undefined
  const item = choice?.item
  const candidate = useVersions(env, item?.id === id ? undefined : item?.id)
  const versions = item?.id === id ? bound : candidate
  const entry = versions.data?.items.find((v) => v.version === choice?.version)
  const matched =
    item &&
    data?.items.includes(item) &&
    !query.isFetching &&
    !versions.isFetching &&
    versions.isSuccess &&
    inScope(versions.data, env, app) &&
    versions.data.currentVersion === item.version &&
    (!hasRevision(item.revision) || versions.data.revision === item.revision) &&
    entry &&
    typeof entry.version === 'string' &&
    validVersion(entry.version) &&
    hasRevision(entry.revision)
  const detail = useDetail(env, matched ? item.id : undefined, {
    version: entry?.version,
    revision: entry?.revision,
  })
  const loading = versions.isFetching || detail.isFetching
  const ready =
    matched &&
    detail.isSuccess &&
    !loading &&
    inScope(detail.data, env, app) &&
    !hasUnsupportedType(detail.data.steps)
  const submit = () => {
    if (ready) apply({ id: item.id, version: entry.version, revision: entry.revision })
  }
  const search = (value: string) => {
    setChoice(undefined)
    setQ(value.trim())
    setPage(1)
  }
  const pick = (row: DeployTemplate) => {
    // 从旧堆栈带入 chooseVersion 时，仍由用户选择版本。
    const same = row.id === id
    setChoice({
      item: row,
      version: same && (manual || version !== undefined) ? version : row.version,
    })
  }
  const columns: Column<DeployTemplate>[] = [
    { key: 'name', title: T.cols.name, render: (_, t) => <span title={t.name}>{t.name}</span> },
    { key: 'version', title: M.current, width: 128, render: (_, t) => <Mono>{t.version}</Mono> },
    {
      key: 'steps',
      title: T.cols.steps,
      width: 82,
      align: 'right',
      render: (_, t) => t.steps?.length ?? M.unknown,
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
      width: 80,
      render: (_, t) => (
        <Button
          variant="outline"
          size="sm"
          aria-pressed={item === t}
          onClick={() => pick(t)}
          disabled={query.isFetching || typeof t.version !== 'string' || !validVersion(t.version)}
        >
          {item === t ? M.selected : M.select}
        </Button>
      ),
    },
  ]

  return (
    <FormDrawer
      open
      size={720}
      readOnly
      title={M.choose}
      onClose={close}
      onSubmit={close}
      cancelText={msg.common.cancel}
      extraFooter={
        <Button disabled={!ready} onClick={submit}>
          {M.confirm}
        </Button>
      }
    >
      <div className="flex h-full min-h-0 flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SearchInput value={q} onChange={search} placeholder={M.search} />
          <RefreshButton
            refreshing={query.isFetching}
            onRefresh={() => {
              setChoice(undefined)
              void query.refetch()
            }}
          />
        </div>
        {data && data.total === undefined && (
          <Notice
            action={
              page > 1 && (
                <Button variant="outline" size="sm" onClick={() => search(q)}>
                  {M.first}
                </Button>
              )
            }
          >
            {M.scope}
          </Notice>
        )}
        <div className="flex min-h-[12rem] flex-auto flex-col">
          <DataTable
            variant="inset"
            key={JSON.stringify([page, pageSize, q])}
            columns={columns}
            rowKey={(t) => t.id}
            data={data?.items}
            query={query}
            page={page}
            pageSize={pageSize}
            total={data?.total}
            noFoot={data?.total === undefined}
            onPageChange={(next, size) => {
              setChoice(undefined)
              setPage(next)
              setPageSize(size)
            }}
            empty={{
              title: T.empty,
              action: page > 1 && (
                <Button variant="outline" onClick={() => search(q)}>
                  {M.first}
                </Button>
              ),
            }}
            noMatch={!!q && { title: T.noMatch, onClear: () => search('') }}
          />
        </div>
        {!item ? (
          <span className="text-13 text-muted-foreground [overflow-wrap:anywhere]">{M.hint}</span>
        ) : (
          <div className="flex min-h-8 flex-wrap items-center gap-3">
            <div className="min-w-0 flex-[1_1_14rem]">
              <div className="truncate font-semibold" title={item.name}>
                {item.name}
              </div>
              <div className="text-13 text-muted-foreground [overflow-wrap:anywhere]" role="status">
                {loading ? M.verify : ready ? M.match : !choice?.version ? L.choose : M.changed}
              </div>
            </div>
            <VersionSelect
              list={versions}
              version={choice?.version}
              label={M.version}
              onChange={(value) => setChoice({ item, version: value })}
            />
          </div>
        )}
        {item && versions.error && (
          <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
        )}
        {matched && detail.error && (
          <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
        )}
      </div>
    </FormDrawer>
  )
}
