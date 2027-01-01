import { useLayoutEffect, useRef, useState } from 'react'
import { ApplicationSelect } from '@/domain/ApplicationSelect/ApplicationSelect'
import { useApplicationCheck, type Selection } from '@/domain/ApplicationSelect/api'
import { TransferProgress } from '@/domain/FileUpload/TransferProgress'
import { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { FileField, Form, FormDrawer, Input, Notice } from '@/kit'
import { useAction, errorText } from '@/lib/query/action'
import { envApi } from '@/lib/env'
import { uploadFile, type Progress } from '@/lib/transfer/upload'
import { checkSignal } from '@/lib/transfer/worker'
import t from '@/lib/transfer/messages.json'
import { configKeys, fileApi, type ConfigSummary } from '../api'
import { languageOf } from '../util'

const F = msg.config.files

export function useConfigUpload(env: string) {
  const current = useRef<AbortController | null>(null)
  const [value, setValue] = useState<Progress>()
  useLayoutEffect(() => () => current.current?.abort(), [])
  async function send(
    blob: Blob,
    commit: (id: string, signal: AbortSignal) => Promise<ConfigSummary>,
  ) {
    const task = new AbortController()
    const { signal } = task
    current.current = task
    try {
      const receipt = await uploadFile(
        envApi(env, '/config-center/files'),
        blob,
        signal,
        (progress) => {
          if (!signal.aborted) setValue(progress)
        },
      )
      checkSignal(signal)
      setValue(undefined)
      return await commit(receipt.uploadId, signal)
    } catch (e) {
      if (signal.aborted) throw new Error(t.resume)
      throw e
    } finally {
      if (current.current === task) {
        current.current = null
        setValue(undefined)
      }
    }
  }
  return {
    send,
    progress: <TransferProgress value={value} pause={() => current.current?.abort()} />,
  }
}

type NewFile = { name: string; application?: Selection; content?: string; file?: File }

export function ConfigFileDrawer({
  env,
  target,
  onClose,
  onSaved,
}: {
  env: string
  target?: ConfigSummary
  onClose: () => void
  onSaved: (f: ConfigSummary) => void
}) {
  const [form] = Form.useForm<NewFile>()
  const [dirty, setDirty] = useState(false)
  const name = (Form.useWatch('name', form) as string | undefined) ?? ''
  const file = Form.useWatch('file', form) as File | undefined
  const check = useApplicationCheck(env, !target)
  const upload = useConfigUpload(env)
  const save = useAction(
    async (v: NewFile) => {
      if (target) {
        if (!v.file) throw new Error(F.requiredFile)
        return upload.send(v.file, (uploadId, signal) =>
          fileApi.update(env, target.id, { expectedVersion: target.version, uploadId }, signal),
        )
      }
      if (v.application) await check(v.application)
      return upload.send(v.file ?? new Blob([v.content ?? '']), (uploadId, signal) =>
        fileApi.create(
          env,
          { name: v.name.trim(), application: v.application?.id, uploadId },
          signal,
        ),
      )
    },
    {
      form,
      success: (item) => (target ? F.saved(item.version) : F.created),
      invalidate: [configKeys.files(env)],
      errorToast: false,
      onSuccess: onSaved,
    },
  )
  return (
    <FormDrawer
      open
      title={target ? F.upload : F.formTitle}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      extraFooter={upload.progress}
      submitText={target ? F.save : msg.config.create}
      error={save.error ? errorText(save.error) : undefined}
      dirty={dirty}
    >
      <Form
        form={form}
        initialValues={{ content: '' }}
        onFinish={(v) => save.mutate(v)}
        onValuesChange={(next) => {
          setDirty(true)
          if (next.file && !target && !form.getFieldValue('name'))
            form.setFieldValue('name', next.file.name)
        }}
      >
        {target ? (
          <Notice type="info">{F.replace(target.name, target.version)}</Notice>
        ) : (
          <>
            <Form.Item
              name="name"
              label={F.name}
              extra={F.nameRule}
              rules={[
                { required: true, whitespace: true, message: F.nameRequired },
                {
                  validator: (_: unknown, v?: string) =>
                    new TextEncoder().encode(v?.trim() ?? '').length > 128 ||
                    /[\0\r\n]/.test(v ?? '')
                      ? Promise.reject(new Error(F.nameRule))
                      : Promise.resolve(),
                },
              ]}
            >
              <Input placeholder={F.namePlaceholder} maxLength={128} autoFocus spellCheck={false} />
            </Form.Item>
            <ApplicationSelect
              env={env}
              binding={{
                label: F.application,
                placeholder: F.applicationAny,
                hint: F.applicationHint,
                option: F.appOption,
              }}
            />
          </>
        )}
        <Form.Item
          name="file"
          label={F.choose}
          extra={target ? t.resume : F.format}
          rules={target ? [{ required: true, message: F.requiredFile }] : []}
        >
          <FileField aria-label={F.choose} disabled={save.isPending} />
        </Form.Item>
        {!file && !target && (
          <Form.Item
            name="content"
            label={F.content}
            rules={[{ required: true, message: F.contentRequired }]}
          >
            <CodeEditor
              value=""
              language={languageOf(name)}
              ariaLabel={F.content}
              minHeight={320}
            />
          </Form.Item>
        )}
      </Form>
    </FormDrawer>
  )
}
