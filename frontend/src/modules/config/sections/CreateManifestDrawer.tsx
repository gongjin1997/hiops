// 新建容器清单：先选产品版本，再从它的容器服务里选一个还没有清单的。
import type { ProductVersionCandidate, VersionProductVersion } from '@/api/schema'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { CodeEditor } from '@/domain/Code/Code'
import { manifestKeys } from '@/domain/Manifests/requests'
import { VersionChoice } from '@/domain/VersionChoice/VersionChoice'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { Link } from '@/lib/router'
import { k8sManifestApi } from '../api'
import { containsMask } from '../util'
import {
  Button,
  ErrorState,
  Field,
  Form,
  FormDrawer,
  Input,
  Notice,
  Select,
  useCloseGuard,
} from '@/kit'

const F = msg.config.files
const M = F.manifests

interface Values {
  serviceName: string
  summary?: string
  content: string
}

export function CreateManifestDrawer({
  env,
  existing,
  onClose,
  onOpen,
}: {
  env: string
  /** 已有清单的服务 */
  existing: string[]
  onClose: () => void
  onOpen: (service: string) => void
}) {
  const [form] = Form.useForm<Values>()
  const [dirty, setDirty] = useState(false)
  const [version, setVersion] = useState<ProductVersionCandidate>()
  const detail = useQuery({
    queryKey: ['product-version', version?.id],
    queryFn: () =>
      api.get<VersionProductVersion>('/system/product-versions/' + enc(version?.id ?? '')),
    enabled: !!version,
  })
  const services = (detail.data?.services ?? [])
    .filter((s) => s.deployMode === 'container')
    .map((s) => s.name)
  const chosen = Form.useWatch('serviceName', form)
  const duplicate = existing.includes(chosen)
  const openExisting = useCloseGuard(dirty, () => onOpen(chosen))
  const create = useAction(
    ({ serviceName, summary, content }: Values) =>
      k8sManifestApi.create(env, serviceName, { content, summary: summary?.trim() }),
    {
      invalidate: [manifestKeys.list(env)],
      errorToast: false,
      form,
      fieldMap: (field) => (field === 'service' ? 'serviceName' : field),
      onSuccess: (saved) => onOpen(saved.serviceName),
    },
  )
  const rejected = isApiError(create.error) && create.error.fieldErrors.length > 0
  return (
    <FormDrawer
      open
      title={M.create}
      onClose={() => {
        if (!create.isPending) onClose()
      }}
      onSubmit={() => form.submit()}
      submitting={create.isPending}
      submitText={msg.config.itemForm.create}
      error={create.error && !rejected ? errorText(create.error) : undefined}
      dirty={dirty}
    >
      <Form
        form={form}
        disabled={create.isPending}
        scrollToFirstError
        initialValues={{ content: '' }}
        onFinish={(values: Values) => create.mutate(values)}
        onValuesChange={() => setDirty(true)}
      >
        <Form.Item extra={M.versionHint}>
          <Field label={M.version} required>
            <VersionChoice
              env={env}
              value={version?.id}
              disabled={create.isPending}
              onChange={(next) => {
                setVersion(next)
                form.resetFields(['serviceName'])
              }}
            />
          </Field>
        </Form.Item>
        {detail.error ? (
          <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
        ) : (
          detail.data &&
          !services.length && (
            <Notice action={<Link to={envHref(env, 'delivery/service-catalog')}>{M.catalog}</Link>}>
              {M.noService}
            </Notice>
          )
        )}
        <Form.Item
          name="serviceName"
          label={M.serviceName}
          rules={[
            { required: true, message: M.serviceRequired },
            {
              validator: (_, name) =>
                existing.includes(name)
                  ? Promise.reject(new Error(M.duplicate))
                  : Promise.resolve(),
            },
          ]}
          extra={
            duplicate && (
              <Button variant="link" onClick={() => void openExisting()}>
                {M.openExisting}
              </Button>
            )
          }
        >
          <Select
            aria-label={M.serviceName}
            searchable
            placeholder={version ? M.servicePlaceholder : M.chooseVersion}
            loading={detail.isFetching}
            disabled={create.isPending || !services.length}
            options={services.map((value) => ({ value }))}
          />
        </Form.Item>
        <Form.Item name="summary" label={M.summary}>
          <Input aria-label={M.summary} placeholder={M.summaryPlaceholder} maxLength={256} />
        </Form.Item>
        <Form.Item
          name="content"
          label={F.content}
          extra={M.contentHint}
          rules={[
            { required: true, whitespace: true, message: F.contentRequired },
            {
              validator: (_, v: string) =>
                containsMask(v ?? '') ? Promise.reject(new Error(M.reenter)) : Promise.resolve(),
            },
          ]}
        >
          <CodeEditor
            value=""
            language="yaml"
            ariaLabel={F.content}
            minHeight={320}
            readOnly={create.isPending}
          />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
