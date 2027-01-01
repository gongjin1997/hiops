import { validArtifact } from './catalog'
import { useLayoutEffect, useRef, useState } from 'react'

import { FileUpload, type UploadItem, type UploadRequest } from '@/domain/FileUpload/FileUpload'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import type { CatalogArtifact as SoftwareArtifact } from '@/api/schema'
import { hashFile, transferFailure, uploadFile } from '@/lib/transfer/upload'
import { checkSignal } from '@/lib/transfer/worker'
import transfer from '@/lib/transfer/messages.json'
import { belongsToEnv, envApi } from '@/lib/env'
import { acceptable, matches, registerArchive, registerPackage } from './upload'
import t from './packageUpload.json'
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

import { samePlatform, platformLabel } from './platform'

const P = msg.ops.packages
const bytes = new TextEncoder()
type Metadata = { name: string; version: string }
type Selection = { file: File; start: (values: Metadata) => void }
type Attempt = Metadata & { file: File; receipt?: SoftwareArtifact; reused?: boolean }
type Props = {
  env: string
  defaults?: Metadata
  platform?: SoftwareArtifact['platform']
  archive?: SoftwareArtifact
  release?: { current: () => boolean }
  known: readonly SoftwareArtifact[] | undefined
  read: () => Promise<SoftwareArtifact[]>
  onClose: () => void
  onSaved: (artifact: SoftwareArtifact, reused: boolean) => void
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

function sameFile(item: SoftwareArtifact, attempt: Attempt) {
  return (
    item.name === attempt.name &&
    item.version === attempt.version &&
    item.filename === attempt.file.name &&
    item.size === attempt.file.size
  )
}

export function PackageUploadDrawer({
  env,
  archive,
  defaults,
  platform,
  release,
  read,
  onClose,
  onSaved,
  known,
}: Props) {
  const [checking, setChecking] = useState<number>()
  const [form] = Form.useForm<Metadata>()
  const metadata = useDraftChanges()
  const [picker, setPicker] = useState(0)
  const [ready, setReady] = useState<Selection>()
  const [row, setRow] = useState<UploadItem<SoftwareArtifact>>()
  const [missing, setMissing] = useState(false)
  const [requestError, setRequestError] = useState<ApiError>()
  const failure = row?.status === 'failed' ? internalError(requestError) : undefined
  const focusField = useRef<keyof Metadata | undefined>(undefined)
  const previous = useRef<Attempt | undefined>(undefined)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const restoreFocus = useRef(false)
  const busy = !ready && row?.status === 'sending'

  useLayoutEffect(() => {
    if (busy || !focusField.current) return
    const name = focusField.current
    focusField.current = undefined
    form.scrollToField(name, { focus: true, block: 'center' })
  }, [busy, form])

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

  async function upload(file: File, { signal, onProgress }: UploadRequest) {
    setRequestError(undefined)
    const last = previous.current
    const values =
      last?.file === file
        ? (archive ??
          (await form.validateFields().catch(() => {
            throw new ApiError(422, t.fields)
          })))
        : await stage(file, signal)
    checkSignal(signal)
    const name = values.name.trim()
    const version = values.version.trim()
    const attempt: Attempt = { name, version, file }

    // 文件行只显示本次操作的安全提示。编号交公共错误条校验，不能把 500 的原文或字段传给文件行。
    function failed(error: unknown, hint: string): never {
      checkSignal(signal)
      if (isApiError(error) && error.status === 500 && Object.hasOwn(error.details, 'requestId')) {
        setRequestError(error)
      }
      throw new ApiError(isApiError(error) ? error.status : 0, hint)
    }

    async function transferPackage() {
      checkAccess()
      previous.current = attempt
      try {
        const result = await uploadFile(envApi(env, '/artifacts'), file, signal, (progress) => {
          if (progress.phase === 'digest') setChecking(progress.percent)
          else {
            setChecking(undefined)
            onProgress(progress.bytes, file.size)
          }
        })
        checkAccess()
        return result
      } catch (error) {
        checkSignal(signal)
        if (isApiError(error) && error.status > 0 && error.status < 500) throw error
        return failed(error, transferFailure(error))
      } finally {
        if (!signal.aborted) setChecking(undefined)
      }
    }

    if (archive) {
      const uploaded = await transferPackage()
      const receipt = await registerArchive(env, archive.id, uploaded.uploadId, signal).catch(
        (error) => {
          if (isApiError(error) && error.status > 0 && error.status < 500) throw error
          return failed(error, t.archiveUnknown)
        },
      )
      checkSignal(signal)
      if (
        receipt?.size !== file.size ||
        typeof receipt.sha512 !== 'string' ||
        !/^[a-f0-9]{128}$/.test(receipt.sha512)
      )
        throw new ApiError(0, t.archiveUnknown)
      return archive
    }

    function checkAccess() {
      checkSignal(signal)
      if (release && !release.current()) throw new ApiError(403, t.accessChanged)
    }

    // A package imported from a product has its own identity. It cannot
    // stand in for a manually registered software release.
    const candidate = (item: SoftwareArtifact) =>
      !item.fromVersion &&
      item.name === name &&
      item.version === version &&
      item.filename === file.name &&
      samePlatform(item.platform, platform)
    async function lookup() {
      checkAccess()
      const items = await read().catch((error) => failed(error, t.readFailed))
      checkAccess()
      return items.find(candidate)
    }

    function verified(item: SoftwareArtifact | undefined, receipt: SoftwareArtifact) {
      if (!item || !belongsToEnv(item, env) || !matches(receipt, item)) {
        throw new ApiError(409, t.mismatch)
      }
      return item
    }

    // 中止不能撤销已经提交的制品。收到有效回执后，重试只读同环境记录。
    if (last?.file === file || known?.some(candidate)) {
      if (last?.file === file && last.receipt && last.name === name && last.version === version)
        return verified(await lookup(), last.receipt)
      previous.current = attempt
      const item = await lookup()
      if (item) {
        if (!validArtifact(item) || !belongsToEnv(item, env) || !sameFile(item, attempt))
          throw new ApiError(409, t.conflict)
        setChecking(0)
        try {
          const hash = await hashFile(file, signal, setChecking)
          checkAccess()
          if (hash !== item.sha256) throw new ApiError(409, t.conflict)
          attempt.reused = true
          return item
        } finally {
          if (!signal.aborted) setChecking(undefined)
        }
      }
    }

    const { uploadId, sha256: digest } = await transferPackage()
    let receipt: SoftwareArtifact
    try {
      receipt = await registerPackage(env, name, version, file.name, uploadId, signal, platform)
    } catch (error) {
      checkSignal(signal)
      if (!isApiError(error) || error.status === 0 || error.status >= 500)
        failed(error, t.uncertain)
      for (const field of error.fieldErrors) {
        if (field.field === 'name' || field.field === 'version') {
          focusField.current ??= field.field
          form.setFields([{ name: field.field, errors: [field.message] }])
        }
      }
      throw error
    }
    checkAccess()
    if (
      !validArtifact(receipt) ||
      !belongsToEnv(receipt, env) ||
      !sameFile(receipt, attempt) ||
      !samePlatform(receipt.platform, platform)
    ) {
      throw new ApiError(0, t.uncertain)
    }
    if (digest !== receipt.sha256) throw new ApiError(409, t.invalidDigest)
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
    if (item?.status === 'uploaded' && item.result)
      onSaved(item.result, previous.current?.reused === true)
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
        initialValues={defaults}
        scrollToFirstError={{ focus: true, block: 'center' }}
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
        {platform && (
          <Field label={t.platform}>
            <span className="break-all">{platformLabel(platform)}</span>
          </Field>
        )}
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
          help={
            busy && checking !== undefined
              ? `${transfer.digest} ${checking}%`
              : (archive ? t.archiveHint : t.tip) + transfer.resume
          }
        >
          <div className={s.picker} hidden={!!ready}>
            <FileUpload<SoftwareArtifact>
              key={picker}
              multiple={false}
              validate={(file) =>
                !file.size ? t.empty : acceptable(file) ? undefined : t.filename
              }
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
