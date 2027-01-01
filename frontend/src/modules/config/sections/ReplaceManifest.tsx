import type { ManifestRevision } from '@/api/schema'
import { useFileTransfer } from '@/domain/FileUpload/useFileTransfer'
import { k8sManifestApi, manifestChangeKeys, manifestUploads } from '@/domain/Manifests/requests'
import { msg } from '@/i18n'
import { FileField, Form, FormDrawer, Notice } from '@/kit'
import type { ManifestRef } from '@/lib/env/product'
import { errorText, useAction } from '@/lib/query/action'
import transfer from '@/lib/transfer/messages.json'

const F = msg.config.files
const M = F.manifests
export function ReplaceManifest({
  env,
  scope,
  base,
  onClose,
  onSaved,
}: {
  env: string
  scope: ManifestRef
  base: ManifestRevision
  onClose: () => void
  onSaved: () => void
}) {
  const [form] = Form.useForm<{ file: File }>()
  const file = Form.useWatch('file', form)
  const upload = useFileTransfer(manifestUploads(env))
  const save = useAction(
    (value: { file: File }) =>
      upload.send(value.file, (uploadId, signal) =>
        k8sManifestApi.save(env, scope, { baseRevisionId: base.id, uploadId }, signal),
      ),
    {
      errorToast: false,
      success: (rev) => M.saved(rev.revision),
      invalidate: manifestChangeKeys(env),
      onSuccess: onSaved,
    },
  )
  return (
    <FormDrawer
      open
      title={F.upload}
      dirty={!!file}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      extraFooter={upload.progress}
      submitText={F.save}
      error={save.error ? errorText(save.error) : undefined}
    >
      <Form form={form} onFinish={(v) => save.mutate(v)}>
        <Notice type="info">{M.replacing(scope.serviceName, base.revision)}</Notice>
        <Form.Item
          name="file"
          label={M.choose}
          extra={transfer.resume}
          rules={[{ required: true, message: M.requiredFile }]}
        >
          <FileField aria-label={M.choose} disabled={save.isPending} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
