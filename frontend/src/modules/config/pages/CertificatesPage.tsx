import { useState } from 'react'
import type { Certificate } from '@/api/schema'
import { msg } from '@/i18n'
import { useSiteTimezone } from '@/lib/auth'
import { siteBoundary, wallTime } from '@/lib/format/calendar'
import { localPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { statusOptions } from '@/lib/status'
import {
  type Column,
  ComboInput,
  DataTable,
  DateTimePicker,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Mono,
  Hint,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { useEnvAccess } from '../util'
import { useCertificates, saveCertificate, certificateKey } from '../api'
const P = msg.config.certificates

// 服务端有两套写法，筛选按页面上看到的三种状态分
const group = (status: string) =>
  status === 'ok' ? 'valid' : status === 'expiring' ? 'expiring_soon' : status

export function CertificatesPage() {
  const { env, can } = useEnvAccess()
  return <Certificates key={env} env={env} canWrite={can('config.item:write')} />
}

function Certificates({ env, canWrite }: { env: string; canWrite: boolean }) {
  const certs = useCertificates(env)
  const list = useListState({ filterKeys: ['status'] })
  const serviceOptions = [
    ...new Set(certs.data?.map((c) => c.serviceName).filter((n): n is string => !!n)),
  ].map((name) => ({ label: name, value: name }))
  const q = list.q.toLowerCase()
  const status = list.filters.status
  const rows = certs.data?.filter(
    (c) =>
      (!status || group(c.expiryStatus) === status) &&
      (!q || [c.name, c.serviceName, c.subject].some((v) => v?.toLowerCase().includes(q))),
  )
  const [certOpen, setCertOpen] = useState(false)
  const zone = useSiteTimezone()
  const [editingCert, setEditingCert] = useState<Certificate>()
  const [certForm] = Form.useForm<{
    name: string
    serviceName?: string
    subject?: string
    expiresAt?: string
  }>()

  const certDraft = useDraftChanges(certOpen)

  function openCert(cert?: Certificate) {
    setEditingCert(cert)
    certForm.resetFields()
    if (cert)
      certForm.setFieldsValue({
        name: cert.name,
        subject: cert.subject,
        serviceName: cert.serviceName,
        expiresAt: wallTime(Date.parse(cert.expiresAt), zone),
      })
    setCertOpen(true)
  }

  const saveCert = useAction(
    (v: Parameters<typeof saveCertificate>[1]) => saveCertificate(env, v),
    {
      invalidate: [certificateKey(env), [env, 'delivery', 'precheck']],
      success: P.certSaved,
      form: certForm,
      onSuccess: () => {
        setCertOpen(false)
        certForm.resetFields()
      },
    },
  )

  const certCols: Column<Certificate>[] = [
    { key: 'n', sort: 'name', title: P.certCols.name, ellipsis: true, dataIndex: 'name' },
    {
      key: 'svc',
      title: P.certCols.service,
      ellipsis: true,
      width: 152,
      maxWidth: 220,
      render: (_, r) => r.serviceName || msg.common.empty,
    },
    {
      key: 'sub',
      title: P.certCols.subject,
      ellipsis: true,
      render: (_, r) =>
        r.subject ? (
          <span title={r.subject}>
            <Mono>{r.subject}</Mono>
          </span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'exp',
      sort: 'expiresAt',
      title: P.certCols.expiresAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.expiresAt} />,
    },
    {
      key: 'days',
      title: P.certCols.days,
      width: 96,
      align: 'right',
      render: (_, r) => (
        <span className="tabular-nums">{P.certDays(Number(r.daysRemaining) || 0)}</span>
      ),
    },
    {
      key: 'st',
      title: P.certCols.status,
      width: 96,
      render: (_, r) => <Status domain="cert" value={r.expiryStatus} />,
    },
    {
      key: 'upd',
      sort: '-updatedAt',
      title: P.certCols.updatedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canWrite)
    certCols.push({
      key: 'ops',
      title: msg.config.items.cols.actions,
      width: 88,
      render: (_, r) => (
        <RowActions
          actions={[{ key: 'edit', label: msg.common.edit, onClick: () => openCert(r) }]}
        />
      ),
    })

  return (
    <>
      <DataTable<Certificate>
        id="config.certificates"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: P.search },
          filters: [
            {
              key: 'status',
              label: P.certCols.status,
              value: status,
              onChange: (v) => list.setFilter('status', v),
              options: statusOptions('cert', ['valid', 'expiring_soon', 'expired']),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: certs.dataUpdatedAt,
          onRefresh: () => void certs.refetch(),
          refreshing: certs.isFetching,
          create: canWrite && { label: P.addCert, onClick: () => openCert() },
        }}
        columns={certCols}
        {...localPage(
          list,
          rows,
          {
            name: (r) => r.name,
            expiresAt: (r) => r.expiresAt,
            updatedAt: (r) => r.updatedAt,
          },
          'expiresAt',
        )}
        rowKey={(r) => r.id}
        query={certs}
        noMatch={list.filtered && { title: P.noMatch, onClear: list.reset }}
        empty={{ title: P.empty }}
      />
      <FormDrawer
        open={certOpen && canWrite}
        dirty={certDraft.dirty}
        title={editingCert ? P.editCert(editingCert.name) : P.addCert}
        submitText={editingCert ? msg.common.save : msg.common.register}
        size={480}
        submitting={saveCert.isPending}
        onClose={() => setCertOpen(false)}
        onSubmit={() => certForm.submit()}
      >
        <Form
          form={certForm}
          onValuesChange={certDraft.markDirty}
          scrollToFirstError
          onFinish={(v) => {
            if (!canWrite || saveCert.isPending) return
            const wall = v.expiresAt
            const expiresAt = siteBoundary(wall, zone, false)
            if (
              !expiresAt ||
              !expiresAt.endsWith('Z') ||
              wallTime(Date.parse(expiresAt), zone) !== wall
            ) {
              certForm.setFields([{ name: 'expiresAt', errors: [P.badTime] }])
              return
            }
            saveCert.mutate({
              id: editingCert?.id,
              updatedAt: editingCert?.updatedAt,
              name: v.name.trim(),
              serviceName: v.serviceName?.trim(),
              subject: v.subject?.trim(),
              expiresAt,
            })
          }}
        >
          <div className="mb-5">
            <Hint>{P.certNote}</Hint>
          </div>
          <Form.Item name="name" label={P.certName} rules={[{ required: true, whitespace: true }]}>
            <Input disabled={!!editingCert} />
          </Form.Item>
          <Form.Item name="serviceName" label={P.certService}>
            <ComboInput clearable options={serviceOptions} />
          </Form.Item>
          <Form.Item name="subject" label={P.certSubject}>
            <Input />
          </Form.Item>
          <Form.Item
            name="expiresAt"
            label={P.certExpires}
            extra={P.timeZone + msg.common.titleSep + zone}
            rules={[{ required: true }]}
          >
            <DateTimePicker placeholder={P.certExpiresPick} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  )
}
