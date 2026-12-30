import { useLayoutEffect, useRef, useState } from 'react'

import { FileUpload, type UploadItem, type UploadRequest } from '@/domain/FileUpload/FileUpload'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import { uploadSoftwareArchive, uploadSoftwarePackage, type SoftwareArtifact } from './api'
import t from './i18n/zh-CN/packageUpload.json'
import s from './packageUpload.module.css'
import {
  Button,
  Bytes,
  Field,
  Form,
  FormDrawer,
  Input,
  internalError,
  Notice,
  useDraftChanges,
} from '@/kit'

const P = msg.ops.packages
const bytes = new TextEncoder()
type Metadata = { name: string; version: string }
type Selection = { file: File; start: (values: Metadata) => void }
type Attempt = Metadata & { file: File; receipt?: SoftwareArtifact }
type Props = {
  env: string
  archive?: SoftwareArtifact
  read: () => Promise<SoftwareArtifact[]>
  onClose: () => void
  onSaved: (artifact: SoftwareArtifact) => void
}

function valid(value: string, limit: number) {
  return !!value && bytes.encode(value).length <= limit && !/[\0\r\n\p{Cs}]/u.test(value)
}

function metadataRule(field: keyof Metadata, limit: number) {
  return {
    validator: (_: unknown, value?: string) =>
      valid(value?.trim() ?? '', limit) ? Promise.resolve() : Promise.reject(new Error(t[field])),
  }
}

function matches(item: SoftwareArtifact, attempt: Attempt) {
  return (
    item.name === attempt.name &&
    item.version === attempt.version &&
    item.filename === attempt.file.name &&
    item.size === attempt.file.size
  )
}

function validateFile(file: File): string | undefined {
  if (file.size === 0) return t.empty
  if (!valid(file.name, 255) || file.name === '.' || file.name === '..' || /[\\/]/.test(file.name))
    return t.filename
  return undefined
}

export function PackageUploadDrawer({ env, archive, read, onClose, onSaved }: Props) {
  const [form] = Form.useForm<Metadata>()
  const metadata = useDraftChanges()
  const [picker, setPicker] = useState(0)
  const [ready, setReady] = useState<Selection>()
  const [row, setRow] = useState<UploadItem<SoftwareArtifact>>()
  const [missing, setMissing] = useState(false)
  const [requestError, setRequestError] = useState<ApiError>()
  const failure = row?.status === 'failed' ? internalError(requestError) : undefined
  const previous = useRef<Attempt | undefined>(undefined)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const restoreFocus = useRef(false)
  const busy = !ready && row?.status === 'sending'

  useLayoutEffect(() => {
    if (ready || !restoreFocus.current) return
    restoreFocus.current = false
    triggerRef.current?.focus({ preventScroll: true })
  }, [ready, picker])

  function removeSelection() {
    previous.current = undefined
    restoreFocus.current = true
    setReady(undefined)
    setRow(undefined)
    setPicker((n) => n + 1)
  }

  // 选择只暂存文件。显式提交前展示待上传行，原控件卸载时同时丢弃等待中的请求。
  function stage(file: File, signal: AbortSignal) {
    return new Promise<Metadata>((resolve, reject) => {
      const cancel = () => reject(signal.reason)
      signal.addEventListener('abort', cancel, { once: true })
      setReady({
        file,
        start(values) {
          signal.removeEventListener('abort', cancel)
          resolve(values)
        },
      })
    })
  }

  async function upload(file: File, { signal }: UploadRequest) {
    setRequestError(undefined)
    const last = previous.current
    const values =
      last?.file === file
        ? (archive ??
          (await form.validateFields().catch(() => {
            throw new ApiError(422, t.fields)
          })))
        : await stage(file, signal)
    signal.throwIfAborted()
    const name = values.name.trim()
    const version = values.version.trim()
    const attempt: Attempt = { name, version, file }

    // 文件行只显示本次操作的安全提示。编号交公共错误条校验，不能把 500 的原文或字段传给文件行。
    function failed(error: unknown, hint: string): never {
      signal.throwIfAborted()
      if (isApiError(error) && error.status === 500 && Object.hasOwn(error.details, 'requestId')) {
        setRequestError(error)
      }
      throw new ApiError(isApiError(error) ? error.status : 0, hint)
    }

    if (archive) {
      previous.current = attempt
      const receipt = await uploadSoftwareArchive(env, archive.id, file, signal).catch((error) => {
        if (isApiError(error) && error.status > 0 && error.status < 500) throw error
        return failed(error, t.archiveUnknown)
      })
      signal.throwIfAborted()
      if (
        receipt?.size !== file.size ||
        typeof receipt.sha512 !== 'string' ||
        !/^[a-f0-9]{128}$/.test(receipt.sha512)
      )
        throw new ApiError(0, t.archiveUnknown)
      return archive
    }

    async function lookup() {
      const items = await read().catch((error) => failed(error, t.readFailed))
      signal.throwIfAborted()
      return items.find((item) => item.name === name && item.version === version)
    }

    function verified(item: SoftwareArtifact | undefined, receipt: SoftwareArtifact) {
      if (
        !item ||
        !matches(item, attempt) ||
        item.id !== receipt.id ||
        item.sha256 !== receipt.sha256
      ) {
        throw new ApiError(409, t.mismatch)
      }
      return item
    }

    // 中止不能撤销已经提交的制品。收到有效回执后，重试只读同环境记录。
    if (last?.file === file) {
      const item = await lookup()
      if (last.receipt && last.name === name && last.version === version)
        return verified(item, last.receipt)
      if (item) throw new ApiError(409, t.conflict)
    }

    previous.current = attempt
    let receipt: SoftwareArtifact
    try {
      receipt = await uploadSoftwarePackage(env, name, version, file, signal)
    } catch (error) {
      signal.throwIfAborted()
      if (!isApiError(error) || error.status === 0 || error.status >= 500)
        failed(error, t.uncertain)
      for (const field of error.fieldErrors) {
        if (field.field === 'name' || field.field === 'version') {
          form.setFields([{ name: field.field, errors: [field.message] }])
        }
      }
      throw error
    }
    signal.throwIfAborted()
    if (
      !receipt?.id ||
      typeof receipt.id !== 'string' ||
      !matches(receipt, attempt) ||
      typeof receipt.sha256 !== 'string' ||
      !/^[a-f0-9]{64}$/.test(receipt.sha256)
    ) {
      throw new ApiError(0, t.uncertain)
    }
    attempt.receipt = receipt
    return verified(await lookup(), receipt)
  }

  function update(items: readonly UploadItem<SoftwareArtifact>[]) {
    const item = items[0]
    setMissing(false)
    setRow(item)
    if (!item) {
      previous.current = undefined
      setRequestError(undefined)
    }
    if (item?.status === 'uploaded' && item.result) onSaved(item.result)
  }

  return (
    <FormDrawer
      open
      title={archive ? t.archive : P.upload}
      dirty={metadata.dirty || !!ready || !!row}
      size={480}
      submitText={archive ? t.archive : msg.common.upload}
      cancelText={msg.common.cancel}
      readOnly={!!row && !ready}
      onClose={onClose}
      onSubmit={() => {
        setMissing(!ready)
        form.submit()
      }}
    >
      <Form
        form={form}
        onValuesChange={metadata.markDirty}
        onFinish={(values) => {
          if (!ready) {
            setMissing(true)
            return
          }
          ready.start(archive ?? values)
          setReady(undefined)
        }}
      >
        {archive ? (
          <Field label={t.manifest}>
            <div className="[overflow-wrap:anywhere]">
              <div>
                {archive.name} · {archive.version}
              </div>
              <bdi>{archive.filename}</bdi>
            </div>
          </Field>
        ) : (
          <>
            <Form.Item name="name" label={P.name} required rules={[metadataRule('name', 128)]}>
              <Input disabled={busy || !!previous.current?.receipt} />
            </Form.Item>
            <Form.Item
              name="version"
              label={P.version}
              required
              rules={[metadataRule('version', 64)]}
            >
              <Input disabled={busy || !!previous.current?.receipt} />
            </Form.Item>
          </>
        )}
        <Field
          label={P.file}
          required
          error={missing ? P.needFile : undefined}
          help={archive ? t.archiveHint : t.tip}
        >
          <div className={s.picker} hidden={!!ready}>
            <FileUpload<SoftwareArtifact>
              key={picker}
              multiple={false}
              maxBytes={archive ? 1024 ** 3 : 128 * 1024 * 1024}
              validate={validateFile}
              triggerRef={triggerRef}
              upload={upload}
              onChange={update}
            />
          </div>
          {ready && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-well p-3 [overflow-wrap:anywhere]">
              <div className="flex flex-col gap-1">
                <bdi>{ready.file.name}</bdi>
                <div className="flex flex-wrap items-center gap-2">
                  <Bytes value={ready.file.size} />
                  <span role="status">{t.ready}</span>
                </div>
              </div>
              <Button
                variant="link"
                aria-label={`${msg.common.remove} ${ready.file.name}`}
                onClick={removeSelection}
              >
                {msg.common.remove}
              </Button>
            </div>
          )}
          {failure && <Notice type="error">{failure.content ?? failure.text}</Notice>}
          {row?.status === 'stopped' && (
            <Notice type="warning">{archive ? t.archiveStopped : t.stop}</Notice>
          )}
        </Field>
      </Form>
    </FormDrawer>
  )
}
