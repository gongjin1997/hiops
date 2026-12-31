import { useState } from 'react'
import { Plus } from 'lucide-react'
import type { ImportRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { errorText, useAction } from '@/lib/query/action'
import {
  Button,
  Checkbox,
  ComboInput,
  ConfirmProvider,
  Disclosure,
  Form,
  FormModal,
  Input,
  Notice,
  toast,
} from '@/kit'
import { deliveryKeys, importPlatformVersion, useVersionSources } from '../api'
import R from '../registrationMessages.json'

const V = msg.delivery.versions

// 窗口与调用方表单并列，独立处理提交、草稿和回焦。创建和规划仍通过环境版本查询核对结果。
export function useVersionImport(
  env: string,
  opts: { onImported?: (id: string) => void; inline?: boolean; disabled?: boolean } = {},
) {
  const perms = usePermissions(env)
  const [modal, setModal] = useState({ open: false, session: 0 })
  const canManage = !perms.error && perms.has('system.integration:write')
  if (!canManage) return { canManage }
  const open = () => setModal((s) => (s.open ? s : { open: true, session: s.session + 1 }))
  const button = (
    <Button variant={opts.inline ? 'link' : undefined} disabled={opts.disabled} onClick={open}>
      {!opts.inline && <Plus />}
      {V.import}
    </Button>
  )
  const dialog = modal.session > 0 && (
    <ConfirmProvider key={modal.session}>
      <ImportDialog
        open={modal.open}
        env={env}
        onClose={() => setModal((s) => ({ ...s, open: false }))}
        onImported={opts.onImported}
      />
    </ConfirmProvider>
  )
  return { canManage, button, dialog, create: { label: V.import, onClick: open } }
}

function hasImportDraft(values: Partial<ImportRequest>): boolean {
  return Boolean(
    values.sourcePath?.length || values.publicKeyBase64?.length || values.requireSignature,
  )
}

function ImportDialog({
  open,
  env,
  onClose,
  onImported,
}: {
  open: boolean
  env: string
  onClose: () => void
  onImported?: (id: string) => void
}) {
  const [dirty, setDirty] = useState(false)
  const [form] = Form.useForm<ImportRequest>()
  const sources = useVersionSources(open)
  const sourceError =
    isApiError(sources.error) && sources.error.status === 422
      ? errorText(sources.error)
      : V.sourceUnavailable
  const options = (sources.data?.items ?? []).map((value) => ({ label: value, value }))

  const doImport = useAction(
    (v: ImportRequest) =>
      importPlatformVersion({
        sourcePath: v.sourcePath.trim(),
        publicKeyBase64: (v.publicKeyBase64 ?? '').trim() || undefined,
        requireSignature: !!v.requireSignature,
      }),
    {
      invalidate: [deliveryKeys.envVersions(env)],
      form,
      errorToast: false,
      success: (pv) => (pv.notice ? '' : R.imported),
    },
  )

  return (
    <FormModal
      open={open}
      width={800}
      title={V.importTitle}
      submitText={V.startImport}
      submitting={doImport.isPending}
      dirty={dirty}
      onClose={() => {
        if (!doImport.isPending) onClose()
      }}
      error={
        doImport.error && !(isApiError(doImport.error) && doImport.error.fieldErrors.length)
          ? errorText(doImport.error)
          : undefined
      }
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        initialValues={{ requireSignature: false }}
        disabled={doImport.isPending}
        onValuesChange={() => {
          setDirty(hasImportDraft(form.getFieldsValue(true)))
          doImport.reset()
        }}
        onFinish={(v) => {
          if (doImport.isPending) return
          doImport.mutate(v, {
            onSuccess: (pv) => {
              onClose()
              if (pv.notice) toast.info(pv.notice)
              if (pv.id) onImported?.(pv.id)
            },
          })
        }}
      >
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="sourcePath"
              label={V.sourcePath}
              extra={
                sources.isError
                  ? sourceError
                  : sources.isSuccess && !options.length
                    ? V.sourceEmpty
                    : V.sourcePathHelp
              }
              rules={[{ required: true, whitespace: true, message: V.sourceRequired }]}
            >
              <ComboInput options={options} clearable placeholder="orders/1.0.0" />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="publicKeyBase64" label={V.publicKey} extra={V.publicKeyHelp}>
              <Input />
            </Form.Item>
          </div>
        </div>
        <Form.Item name="requireSignature" valuePropName="checked">
          <Checkbox>{V.requireSignature}</Checkbox>
        </Form.Item>
        <div className="space-y-3">
          <Disclosure label={V.sourceLayout}>
            <div className="space-y-2">
              {V.sourceExamples.map((example) => (
                <p key={example}>{example}</p>
              ))}
            </div>
          </Disclosure>
          <Notice type="info">{R.importHelp}</Notice>
        </div>
      </Form>
    </FormModal>
  )
}
