// 批量粘贴（页面设计「配置中心」）：每行一条 键=值，先由服务端对照现状算出每一行会怎么改，确认后整批一起保存。
// 预览之后有人改过这些配置项，服务端拒绝保存，要重新预览。
import { useState } from 'react'
import type { ConfigItemBatchChange, ConfigItemBatchResult, ConfigLabel } from '@/api/schema'
import { msg } from '@/i18n'
import { useAction, errorText } from '@/lib/query/action'
import { configChangeKeys } from '@/lib/query/config'
import { isApiError } from '@/lib/request/errors'
import { configApi } from '../api'
import { parseKeyValueLines } from '../util'
import {
  Button,
  type Column,
  DataTable,
  FormModal,
  Field,
  Input,
  Hint,
  LOADED,
  Mono,
  Notice,
  StatusTag,
  Textarea,
  toast,
} from '@/kit'

const T = msg.config
const P = T.paste
type Row = ConfigItemBatchChange & { value: string }
const tones = {
  create: 'success',
  update: 'processing',
  replaceSecret: 'warning',
  keepSecret: 'neutral',
  same: 'neutral',
} as const
const changes = (r: ConfigItemBatchChange) => r.action !== 'same' && r.action !== 'keepSecret'

const columns: Column<Row>[] = [
  {
    key: 'key',
    title: T.items.cols.key,
    width: 220,
    ellipsis: true,
    render: (_, r) => <Mono>{r.key}</Mono>,
  },
  {
    key: 'action',
    title: P.result,
    width: 140,
    render: (_, r) => (
      <StatusTag tone={tones[r.action]} icon={false}>
        {P.actions[r.action]}
      </StatusTag>
    ),
  },
  {
    key: 'before',
    title: P.before,
    render: (_, r) =>
      r.action === 'replaceSecret' || r.action === 'keepSecret' ? (
        T.items.encrypted
      ) : (
        <span title={r.before}>
          <Mono>{r.before || msg.common.empty}</Mono>
        </span>
      ),
  },
  {
    key: 'after',
    title: P.after,
    render: (_, r) =>
      !changes(r) ? (
        msg.common.empty
      ) : r.action === 'replaceSecret' ? (
        T.items.encrypted
      ) : (
        <span title={r.value}>
          <Mono>{r.value || msg.common.empty}</Mono>
        </span>
      ),
  },
]

export function BatchPaste({
  env,
  label,
  service,
  onClose,
}: {
  env: string
  label?: ConfigLabel
  service: boolean
  onClose: () => void
}) {
  const [text, setText] = useState('')
  const [name, setName] = useState('')
  const serviceName = service ? name.trim() : undefined
  const missingService = service && !serviceName
  const [preview, setPreview] = useState<ConfigItemBatchResult>()
  const [tried, setTried] = useState(false)
  const { entries, badLines } = parseKeyValueLines(text)
  const send = useAction(
    (previewId: string | undefined) =>
      configApi.saveBatch(env, {
        labelId: label?.id,
        serviceName,
        items: entries.map(({ key, value }) => ({ key, value })),
        previewId,
      }),
    {
      errorToast: false,
      invalidate: (result) => (result.saved ? configChangeKeys(env) : []),
      onSuccess: (result) => {
        if (!result.saved) return setPreview(result)
        toast.success(P.saved(result.items.filter(changes).length))
        onClose()
      },
    },
  )
  const back = () => {
    setPreview(undefined)
    send.reset()
  }
  // 服务端说的是第几条，换成原文的第几行
  const failure = (error: unknown) => {
    const fields = isApiError(error) ? error.fieldErrors : []
    if (!fields.length) return errorText(error)
    return fields
      .map((f) => {
        const line = entries[Number(/^items\[(\d+)\]/.exec(f.field)?.[1])]?.line
        return line ? P.lineError(line, f.message) : f.message
      })
      .join(msg.common.itemSep)
  }
  const rows = preview?.items.map((r, i) => ({ ...r, value: entries[i].value }))
  const changed = rows?.filter(changes).length ?? 0
  const secrets = rows?.filter((r) => r.action === 'replaceSecret').length ?? 0
  return (
    <FormModal
      open
      width={800}
      title={P.title(
        label?.name ?? (service ? serviceName || T.items.service : T.items.environment),
      )}
      dirty={!!text.trim()}
      onClose={onClose}
      submitting={send.isPending}
      submitText={preview ? P.save(changed) : P.preview}
      readOnly={!!preview && !changed}
      onSubmit={() =>
        !send.isPending &&
        (entries.length && !badLines.length && !missingService
          ? send.mutate(preview?.previewId)
          : setTried(true))
      }
      error={
        send.error
          ? failure(send.error)
          : tried && missingService
            ? T.itemForm.serviceRequired
            : tried && !entries.length
              ? P.required
              : undefined
      }
      extraFooter={
        preview && (
          <Button variant="outline" disabled={send.isPending} onClick={back}>
            {P.back}
          </Button>
        )
      }
    >
      {preview ? (
        <div className="flex flex-col gap-3">
          {secrets > 0 && <Notice type="warning">{P.secrets(secrets)}</Notice>}
          {!changed && <Notice>{P.same}</Notice>}
          <DataTable<Row>
            variant="bare"
            noFoot
            columns={columns}
            rowKey={(r) => r.key}
            data={rows}
            query={LOADED}
            empty={{ title: P.same }}
            ariaLabel={P.preview}
          />
        </div>
      ) : (
        <div className="flex flex-col gap-2">
          {service && (
            <Field label={T.itemForm.service} required>
              <Input
                maxLength={128}
                value={name}
                onChange={(e) => {
                  setName(e.target.value)
                  send.reset()
                }}
                disabled={send.isPending}
              />
            </Field>
          )}
          <Textarea
            aria-label={P.action}
            disabled={send.isPending}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              send.reset()
            }}
            rows={12}
            placeholder={P.placeholder}
            spellCheck={false}
          />
          <Hint>{P.hint}</Hint>
          {!!badLines.length && (
            <Notice type="warning">{P.badLines(badLines.join(msg.common.itemSep))}</Notice>
          )}
        </div>
      )}
    </FormModal>
  )
}
