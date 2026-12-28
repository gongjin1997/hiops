// 上传制品：发起发布时就地上传，上传后核对回执与列表，并把新制品选进表单。制品的列表和下载在“运维作业 › 软件仓库”。
import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { releasePackages, warehousePackages } from '@/domain/RepositoryFiles/catalog'
import { applyFormFieldErrors, isApiError } from '@/lib/request/errors'
import type { Access } from './access'
import { check } from './data'
import { useOperation } from './operation'
import { acceptable, upload } from './transfers'
import L from './messages.json'
import { FileField, Form, FormDrawer, Input, toast, useUnsavedGuard } from '@/kit'

const utf8Bytes = (v: string) => new TextEncoder().encode(v).length

export function Upload({
  s,
  close,
  choose,
}: {
  s: Access
  close: () => void
  choose?: (id: string) => void
}) {
  const [form] = Form.useForm<{ name: string; version: string; file?: File }>()
  const [file, setFile] = useState<File>()
  const [dirty, setDirty] = useState(false)
  const [pendingFocus, setPendingFocus] = useState<(string | number)[][]>([])
  const client = useQueryClient()
  const { run, error, busy } = useOperation(s)
  useUnsavedGuard(dirty)
  useEffect(() => {
    if (busy || pendingFocus.length === 0) return
    const target =
      pendingFocus.find((name) => form.getFieldInstance(name as never) != null) ?? pendingFocus[0]
    if (target) {
      try {
        form.scrollToField(target as Parameters<typeof form.scrollToField>[0], {
          focus: true,
          block: 'center',
        })
      } catch {
        // 忽略无布局测试环境异常
      }
    }
    setPendingFocus([])
  }, [busy, form, pendingFocus])
  return (
    <FormDrawer
      open
      title={L.upload}
      size={480}
      readOnly={error === L.unavailable}
      submitting={busy}
      dirty={dirty}
      onSubmit={() => form.submit()}
      onClose={() => {
        if (!busy) close()
      }}
      error={error}
      submitText={L.upload}
    >
      <Form
        name="artifact-upload"
        form={form}
        disabled={busy}
        scrollToFirstError={{ focus: true, block: 'center' }}
        onValuesChange={(changed) => {
          setDirty(true)
          const names = Object.keys(changed)
          if (names.length > 0)
            form.setFields(
              names.map((name) => ({ name, errors: [] })) as Parameters<typeof form.setFields>[0],
            )
        }}
        onFinish={({ name, version }) =>
          void run(async (signal) => {
            if (!acceptable(file)) throw new Error(L.invalid)
            try {
              const result = await upload(s, name.trim(), version.trim(), file, signal)
              const key = [...releasePackages(s.env), s.key]
              await client.cancelQueries({ queryKey: key })
              check(s, signal)
              client.setQueryData(key, result.rows)
              void client.invalidateQueries({ queryKey: warehousePackages(s.env) })
              choose?.(result.id)
              void toast.success(L.uploadSuccess)
              close()
            } catch (err) {
              if (signal.aborted) return
              if (isApiError(err) && err.status === 422 && err.fieldErrors.length > 0) {
                const res = applyFormFieldErrors(
                  (fields) => form.setFields(fields as Parameters<typeof form.setFields>[0]),
                  err,
                )
                if (res.fields.length > 0) {
                  setPendingFocus(res.fields)
                  if (res.fields.some((n) => form.getFieldInstance(n as never) != null)) return
                }
              }
              throw err
            }
          }, true)
        }
      >
        <Form.Item
          label={L.artifact}
          name="name"
          rules={[
            { required: true, whitespace: true },
            {
              validator: (_, v: string) =>
                !v || utf8Bytes(v.trim()) <= 128
                  ? Promise.resolve()
                  : Promise.reject(L.nameTooLong),
            },
          ]}
        >
          <Input maxLength={128} />
        </Form.Item>
        <Form.Item
          label={L.version}
          name="version"
          rules={[
            { required: true, whitespace: true },
            {
              validator: (_, v: string) =>
                !v || utf8Bytes(v.trim()) <= 64
                  ? Promise.resolve()
                  : Promise.reject(L.versionTooLong),
            },
          ]}
        >
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item
          label={L.file}
          name="file"
          extra={L.limit}
          rules={[
            { required: true },
            {
              validator: (_, f) =>
                acceptable(f) ? Promise.resolve() : Promise.reject(L.fileError),
            },
          ]}
        >
          <FileField disabled={busy} aria-label={L.file} value={file} onChange={setFile} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
