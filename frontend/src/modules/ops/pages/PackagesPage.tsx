import { platformLabel } from '@/domain/RepositoryFiles/platform'
// 软件仓库（页面设计「软件仓库」，列表模式）：管理不可覆盖的发布软件包制品，支持上传制品与清单对应的归档、SHA-256 复制与下载。
import { useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { releasePackages } from '@/domain/RepositoryFiles/catalog'

import { Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { useMe, usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useListState, localPage } from '@/lib/list'
import { useSoftwarePackages } from '@/domain/RepositoryFiles/warehouse'
import { softwareDownloadUrl, type SoftwareArtifact } from '../api'
import { PackageUploadDrawer } from '@/domain/RepositoryFiles/PackageUploadDrawer'
import t from '@/domain/RepositoryFiles/packageUpload.json'
import {
  Button,
  Bytes,
  type Column,
  CopyText,
  DataTable,
  Digits,
  Mono,
  Notice,
  Person,
  RowActions,
  Time,
  TIME_WIDTH,
  toast,
} from '@/kit'

const P = msg.ops.packages

const canArchive = (r: SoftwareArtifact) => r.packageFormat === 'elasticsearch-tar'

export function PackagesPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const perms = usePermissions(env)
  const canWrite =
    !!me.data?.user.id &&
    !me.error &&
    !perms.error &&
    perms.all('ops.record:read', 'ops.software:write')
  return (
    <Warehouse
      key={JSON.stringify([env, me.data?.user.id, canWrite])}
      env={env}
      canWrite={canWrite}
    />
  )
}

function Warehouse({ env, canWrite }: { env: string; canWrite: boolean }) {
  const client = useQueryClient()
  const list = useListState()

  const query = useSoftwarePackages(env)
  const [upload, setUpload] = useState<true | SoftwareArtifact>()
  const archive = upload === true ? undefined : upload
  function openUpload(target: true | SoftwareArtifact) {
    toast.destroy('package-upload')
    setUpload(target)
  }
  const [saved, setSaved] = useState<{ id: string; filter: string }>()

  const rows = useMemo(() => {
    if (query.data === undefined) return undefined
    const kw = list.q.trim().toLowerCase()
    return query.data.filter(
      (r) =>
        !kw ||
        r.name.toLowerCase().includes(kw) ||
        r.version.toLowerCase().includes(kw) ||
        r.filename.toLowerCase().includes(kw) ||
        (r.platform && platformLabel(r.platform).toLowerCase().includes(kw)),
    )
  }, [query.data, list.q])

  const cols: Column<SoftwareArtifact>[] = [
    { key: 'name', sort: 'name', title: P.cols.name, dataIndex: 'name' },
    {
      key: 'source',
      title: P.cols.source,
      width: 96,
      showFrom: 1160,
      render: (_, r) => (r.fromVersion ? P.delivery : P.manual),
    },
    {
      key: 'ver',
      title: P.cols.version,
      width: 100,
      render: (_, r) => <Digits>{r.version}</Digits>,
    },
    {
      key: 'file',
      title: P.cols.filename,
      render: (_, r) => (
        <Mono>
          {[r.filename, r.platform && platformLabel(r.platform)].filter(Boolean).join(' · ')}
        </Mono>
      ),
    },
    {
      key: 'sha',
      title: P.cols.digest,
      width: 180,
      showFrom: 1400,
      render: (_, r) => <CopyText value={r.sha256} />,
    },
    {
      key: 'sz',
      sort: '-size',
      title: P.cols.size,
      width: 104,
      align: 'right',
      render: (_, r) => <Bytes value={r.size} />,
    },
    {
      key: 'by',
      title: P.cols.uploader,
      width: 96,
      showFrom: 1160,
      render: (_, r) => <Person name={formatActorName(r.createdByName)} />,
    },
    {
      key: 'at',
      sort: '-createdAt',
      title: P.cols.uploadedAt,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'ops',
      title: P.cols.actions,
      width: canWrite && query.data?.some(canArchive) ? 152 : 100,
      render: (_, r) => (
        <RowActions
          actions={[
            {
              key: 'dl',
              label: P.download,
              onClick: () =>
                window.open(softwareDownloadUrl(env, r.id), '_blank', 'noopener,noreferrer'),
            },
            canWrite &&
              canArchive(r) && {
                key: 'archive',
                label: t.archive,
                onClick: () => openUpload(r),
              },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<SoftwareArtifact>
        id="ops.packages"
        columns={cols}
        {...localPage(
          list,
          rows,
          {
            name: (r) => r.name,
            size: (r) => r.size,
            createdAt: (r) => r.createdAt,
          },
          'name',
        )}
        rowKey={(r) => r.id}
        query={query}
        noMatch={list.filtered && { title: P.noMatch, onClear: list.reset }}
        empty={{ title: P.empty, description: P.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: P.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          create: canWrite && {
            label: P.upload,
            icon: <Upload aria-hidden />,
            onClick: () => openUpload(true),
          },
        }}
        notice={
          list.filtered &&
          saved?.filter === list.q &&
          !(rows ?? []).some((row) => row.id === saved.id) && (
            <Notice
              action={
                <Button variant="link" onClick={list.reset}>
                  {msg.common.clearFilters}
                </Button>
              }
            >
              {t.hidden}
            </Notice>
          )
        }
      />
      {canWrite && upload && (
        <PackageUploadDrawer
          env={env}
          archive={archive}
          known={query.data}
          onClose={() => setUpload(undefined)}
          read={async () => (await query.refetch({ throwOnError: true })).data ?? []}
          onSaved={(artifact, reused) => {
            if (!archive) {
              void client.invalidateQueries({ queryKey: releasePackages(env) })
              setSaved({ id: artifact.id, filter: list.q })
            }
            setUpload(undefined)
            void toast.success({
              key: 'package-upload',
              content: archive ? t.archiveDone : reused ? t.reused : P.uploaded,
            })
          }}
        />
      )}
    </>
  )
}
