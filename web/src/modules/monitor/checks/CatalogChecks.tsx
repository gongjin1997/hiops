import { useState } from 'react'

import { Link } from '@/lib/router'
import { useQuery } from '@tanstack/react-query'
import type {
  ProductVersionCandidate,
  ProductVersionCandidates,
  ProductVersionListItem,
} from '@/api/schema'
import { api, enc } from '@/lib/request/client'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  ErrorState,
  Field,
  FormDrawer,
  Loading,
  Notice,
  RemoteSelect,
} from '@/kit'
import { msg } from '@/i18n'
import { envApi, envHref } from '@/lib/env'
import { labelOf } from '@/lib/status'
import T from '../incidentMessages.json'

const C = msg.delivery.catalog
interface CheckSpec {
  name: string
  kind: string
  execution: string
  target: string
}
interface ProductVersion extends Pick<
  ProductVersionListItem,
  'id' | 'scope' | 'envId' | 'product' | 'version'
> {
  services?: { name: string; checks?: CheckSpec[] }[]
}
type Row = CheckSpec & { service: string; key: string }
const columns: Column<Row>[] = [
  { key: 'service', title: C.cols.name, dataIndex: 'service' },
  { key: 'name', title: C.checkCols.name, dataIndex: 'name' },
  {
    key: 'kind',
    title: C.checkCols.kind,
    width: 96,
    render: (_, r) => labelOf(C.checkKind, r.kind, 'delivery.checkKind'),
  },
  {
    key: 'where',
    title: C.checkCols.execution,
    width: 96,
    render: (_, r) => labelOf(C.execution, r.execution, 'delivery.checkExec'),
  },
  { key: 'target', title: C.checkCols.target, dataIndex: 'target' },
]

function visible(item: ProductVersion, env: string) {
  return (
    item.id &&
    (item.scope === 'platform' ? !item.envId : item.scope === 'env_local' && item.envId === env)
  )
}

function CatalogTable({ env }: { env: string }) {
  const [current, setCurrent] = useState<ProductVersionCandidate>()
  const detail = useQuery({
    queryKey: [env, 'monitor', 'catalog', current?.id],
    enabled: !!current,
    gcTime: 0,
    retry: false,
    queryFn: ({ signal }) =>
      api.get<ProductVersion>(`/system/product-versions/${enc(current!.id)}`, { signal }),
  })
  const item = detail.data
  const matches =
    item &&
    current &&
    item.id === current.id &&
    visible(item, env) &&
    item.product === current.product &&
    item.version === current.version
  const rows = matches
    ? (item.services ?? []).flatMap((service, i) =>
        (service.checks ?? []).map((check, j) => ({
          ...check,
          key: `${i}-${j}`,
          service: service.name,
        })),
      )
    : []
  return (
    <div className="flex flex-col gap-6">
      <Field
        label={C.version}
        help={<Link to={envHref(env, 'delivery/service-catalog')}>{T.catalogLink}</Link>}
      >
        <RemoteSelect<ProductVersionCandidate>
          aria-label={C.version}
          placeholder={C.version}
          value={current?.id}
          queryKey={[env, 'monitor', 'catalog-versions']}
          fetchPage={(q, cursor, signal) =>
            api.get<ProductVersionCandidates>(envApi(env, '/product-versions/candidates'), {
              query: { q, cursor, limit: 50 },
              signal,
            })
          }
          itemLabel={(v) => `${v.product} · ${v.version} (${v.name || v.id})`}
          onChange={(_, next) => setCurrent(next)}
          onLoad={({ error }) => {
            if (error) setCurrent(undefined)
          }}
        />
      </Field>
      {!current ? (
        <EmptyState compact title={T.pickVersion} />
      ) : detail.isFetching ? (
        <Loading />
      ) : detail.error ? (
        <ErrorState compact error={detail.error} onRetry={() => void detail.refetch()} />
      ) : !matches ? (
        <Notice type="warning">{T.catalogChanged}</Notice>
      ) : (
        <DataTable<Row>
          variant="inset"
          noFoot
          query={detail}
          rowKey={(r) => r.key}
          columns={columns}
          data={rows}
          empty={{ title: T.noChecks }}
          ariaLabel={T.delivery}
        />
      )}
    </div>
  )
}

// Version checks belong to an immutable delivery model. They never share the
// action column or the mutation key of a periodic check.
export function CatalogChecks({ env }: { env: string }) {
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  return (
    <>
      <Button variant="outline" onClick={() => setOpen(true)}>
        {T.delivery}
      </Button>
      {open && (
        <FormDrawer open readOnly size={720} title={T.delivery} onClose={close} onSubmit={close}>
          <CatalogTable env={env} />
        </FormDrawer>
      )}
    </>
  )
}
