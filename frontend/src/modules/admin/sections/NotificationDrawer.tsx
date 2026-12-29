import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'

import { msg } from '@/i18n'
import { isApiError, errorRequestId } from '@/lib/request/errors'
import F from '../notificationMessages.json'
import { notify as N } from '../integrationMessages.json'
import {
  availableKinds,
  channelBody,
  createSaveIntent,
  draftErrors,
  notifications,
  robotHosts,
  testSummary,
  type Channel,
  type ChannelList,
  type Draft,
  type Purpose,
} from '../notifications'
import type { NotificationModel } from '../useNotificationChannels'
import {
  Checkbox,
  CheckboxGroup,
  CopyText,
  DescriptionList,
  Form,
  FormDrawer,
  Input,
  Notice,
  NumberInput,
  Select,
  Switch,
  Textarea,
  Time,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const C = msg.admin.common
export const purposeText = (purposes: Purpose[]) =>
  purposes.map((p) => N[p]).join(msg.common.listSep) || msg.common.empty

export function ChannelDetails({ item }: { item: Channel }) {
  const test = item.lastTest
  const isSMTP = item.kind === 'smtp'
  return (
    <DescriptionList
      columns={2}
      items={[
        { label: N.name, value: item.name },
        { label: N.kind, value: F.kinds[item.kind] },
        { label: N.purposes, value: purposeText(item.purposes) },
        { label: C.enabled, value: item.enabled ? C.yes : C.no },
        { label: N.host, value: item.urlHost || (item.hasUrl ? C.configured : C.unconfigured) },
        isSMTP &&
          !!item.smtpTlsMode && { label: F.smtpTlsMode, value: F.smtpTlsModes[item.smtpTlsMode] },
        isSMTP && !!item.smtpFrom && { label: F.smtpFrom, value: item.smtpFrom },
        isSMTP &&
          !!item.smtpTo?.length && { label: F.smtpTo, value: item.smtpTo.join(msg.common.listSep) },
        isSMTP && { label: F.smtpUsername, value: item.smtpUsername || msg.common.empty },
        isSMTP && {
          label: F.smtpPassword,
          value: item.hasSmtpPassword ? C.configured : C.unconfigured,
        },
        !isSMTP &&
          item.kind !== 'wecom' && {
            label: N.secret,
            value: item.hasSigningSecret ? C.configured : C.unconfigured,
          },
        { label: C.updatedAt, value: <Time value={item.updatedAt} /> },
        { label: C.lastTestedAt, value: <Time value={test?.finishedAt ?? test?.createdAt} /> },
        !!test && { label: C.lastTestMessage, value: testSummary(item, test) },
        !!test?.requestId && { label: N.requestId, value: <CopyText value={test.requestId} /> },
      ]}
    />
  )
}

interface Props {
  original?: Channel
  model: NotificationModel
  list: ChannelList
  onClose: () => void
  onSaved: (item: Channel, confirmed: boolean) => void
}

const fields: Record<keyof Draft, string> = {
  kind: F.choose,
  name: N.nameInvalid,
  purposes: N.purposeRequired,
  url: N.addressInvalid,
  enabled: N.invalid,
  signingSecret: N.secretInvalid,
  clearSigningSecret: N.secretInvalid,
  smtpHost: F.smtpHostInvalid,
  smtpPort: F.smtpPortInvalid,
  smtpTlsMode: N.invalid,
  smtpFrom: F.smtpFromInvalid,
  smtpToText: F.smtpToInvalid,
  smtpUsername: F.smtpUsernameRequired,
  smtpPassword: F.smtpPasswordNeed,
  clearSmtpPassword: N.secretInvalid,
}

const apiFieldToDraft = (field: string): keyof Draft | undefined => {
  if (field === 'smtpTo') return 'smtpToText'
  return Object.hasOwn(fields, field) ? (field as keyof Draft) : undefined
}

export function NotificationDrawer({ original, list, model, onClose, onSaved }: Props) {
  const [form] = Form.useForm<Draft>()
  const confirm = useConfirm()
  const [dirty, setDirty] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ReactNode>()
  const [conflict, setConflict] = useState<Channel | 'failed' | 'removed'>()
  const lock = useRef(false)
  const active = useRef(false)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  const [intent] = useState(createSaveIntent)
  useUnsavedGuard(dirty)
  const enabled = Form.useWatch('enabled', form) ?? original?.enabled ?? true
  const address = Form.useWatch('url', form)?.trim()
  const clear = Form.useWatch('clearSigningSecret', form)
  const clearSmtp = Form.useWatch('clearSmtpPassword', form)
  const smtpHostVal = Form.useWatch('smtpHost', form)?.trim()
  const smtpPortVal = Form.useWatch('smtpPort', form)
  const smtpUserVal = Form.useWatch('smtpUsername', form)?.trim()
  const source = typeof conflict === 'object' ? conflict : original
  const disabling = source?.enabled && !enabled
  const kinds = availableKinds(list)
  const [initialKind] = useState(original?.kind ?? kinds[0])
  const kind = Form.useWatch('kind', { form, preserve: true }) ?? initialKind
  const isSMTP = kind === 'smtp'
  const signed = !isSMTP && kind !== 'wecom'
  const host = isSMTP || kind === 'webhook' ? undefined : robotHosts[kind]
  const [switched, setSwitched] = useState(false)
  const [invalid, setInvalid] = useState<string[]>([])
  const unavailable = !kinds.includes(kind) || (!!source && source.kind !== kind)
  const initial: Draft = {
    kind: initialKind,
    enabled: original?.enabled ?? true,
    name: original?.name ?? '',
    purposes: original?.purposes ?? list.purposes,
    ...(original?.kind === 'smtp'
      ? {
          smtpHost: original.smtpHost,
          smtpPort: original.smtpPort,
          smtpTlsMode: original.smtpTlsMode ?? 'starttls',
          smtpFrom: original.smtpFrom,
          smtpToText: original.smtpTo?.join('\n'),
          smtpUsername: original.smtpUsername,
        }
      : { smtpTlsMode: 'starttls' }),
  }

  const reread = async () => {
    const latest = await model.refresh()
    if (!active.current) return
    setConflict(latest ? (latest.items.find((c) => c.id === original?.id) ?? 'removed') : 'failed')
  }

  const showFields = (problems: Partial<Record<keyof Draft, string>>) => {
    const names = Object.keys(problems) as (keyof Draft)[]
    if (!names.length) return false
    setInvalid(names)
    form.setFields(names.map((name) => ({ name, errors: [problems[name]!] })))
    window.requestAnimationFrame(() => {
      if (active.current) form.scrollToField(names[0], { focus: true, block: 'center' })
    })
    return true
  }

  const submit = async (values: Draft) => {
    const draft = { ...values, kind }
    if (!active.current || lock.current || !model.write || unavailable) return
    setError(undefined)
    // 无本地规则的控件不会在重提时自动清除上一轮服务端错误。
    const previous = (Object.keys(fields) as (keyof Draft)[]).filter(
      (name) => form.getFieldError(name).length,
    )
    if (previous.length) form.setFields(previous.map((name) => ({ name, errors: [] })))
    setInvalid([])
    if (showFields(draftErrors(draft, list, source))) return
    lock.current = true
    setBusy(true)
    try {
      if (conflict === 'failed') return await reread()
      if (conflict === 'removed') return
      const body = channelBody(draft, list, source)
      if (
        conflict &&
        !(await confirm({
          title: N.compare,
          danger: true,
          okText: N.overwrite,
          width: 720,
          content: (
            <div className="flex flex-col gap-4">
              <DescriptionList
                columns={2}
                items={[
                  { label: N.latest, value: <b>{conflict.name}</b> },
                  { label: N.draft, value: <b>{body.name}</b> },
                  {
                    label: N.purposes,
                    value: conflict.enabled ? purposeText(conflict.purposes) : C.disabled,
                  },
                  { label: N.purposes, value: enabled ? purposeText(body.purposes) : C.disabled },
                  { label: N.host, value: conflict.urlHost || C.unconfigured },
                  !isSMTP && {
                    label: N.address,
                    value: 'url' in body && body.url ? N.replacement : N.retained,
                  },
                  isSMTP && {
                    label: F.smtpHost,
                    value: 'smtpHost' in body && body.smtpHost ? N.replacement : N.retained,
                  },
                  signed && {
                    label: N.secret,
                    value: conflict.hasSigningSecret ? C.configured : C.unconfigured,
                  },
                  signed && {
                    label: N.secret,
                    value:
                      'clearSigningSecret' in body && body.clearSigningSecret
                        ? N.clear
                        : 'signingSecret' in body && body.signingSecret
                          ? N.replacement
                          : N.retained,
                  },
                  isSMTP && {
                    label: F.smtpPassword,
                    value: conflict.hasSmtpPassword ? C.configured : C.unconfigured,
                  },
                  isSMTP && {
                    label: F.smtpPassword,
                    value:
                      'clearSmtpPassword' in body && body.clearSmtpPassword
                        ? F.clearSmtpPassword
                        : 'smtpPassword' in body && body.smtpPassword
                          ? N.replacement
                          : N.retained,
                  },
                ]}
              />
              <Notice type="warning">{N.overwriteHint}</Notice>
            </div>
          ),
        }))
      )
        return
      if (
        disabling &&
        !(await confirm({
          title: N.disable + msg.common.titleSep + source.name,
          content: N.disabledHint,
          okText: msg.common.disable,
          danger: true,
        }))
      )
        return
      if (
        'clearSigningSecret' in body &&
        body.clearSigningSecret &&
        !(await confirm({
          title: N.clear,
          content: N.clearConfirm,
          okText: msg.common.clear,
          danger: true,
        }))
      )
        return
      if (
        'clearSmtpPassword' in body &&
        body.clearSmtpPassword &&
        !(await confirm({
          title: F.clearSmtpPassword,
          content: F.clearSmtpPasswordConfirm,
          okText: msg.common.clear,
          danger: true,
        }))
      )
        return
      if (!active.current) return
      const saved = await notifications.save(source?.id, body, intent(body))
      if (!active.current) return
      if (
        !saved?.id ||
        !saved.revision ||
        saved.kind !== kind ||
        (source && saved.id !== source.id)
      )
        throw new Error(N.saveError)
      form.resetFields()
      setDirty(false)
      const latest = await model.refresh()
      if (active.current)
        onSaved(
          saved,
          !!latest?.items.some(
            (c) => c.id === saved.id && c.kind === saved.kind && c.revision === saved.revision,
          ),
        )
    } catch (e) {
      if (!active.current) return
      if (isApiError(e)) {
        if (e.status === 403) return await model.revoke()
        const problems: Partial<Record<keyof Draft, string>> = {}
        for (const f of e.fieldErrors) {
          const key = apiFieldToDraft(f.field)
          if (!key || (!enabled && key !== 'name') || disabling) continue
          if (
            (!signed && (key === 'signingSecret' || key === 'clearSigningSecret')) ||
            (key === 'kind' && (original || kinds.length === 1))
          )
            continue
          if (
            key === 'name' &&
            (/duplicate/i.test(f.message) ||
              f.message.includes(N.duplicateMarker) ||
              f.message.includes(N.existsMarker))
          ) {
            problems.name = N.duplicate
          } else if (key === 'url' && host && f.message.includes(F.policyMarker)) {
            problems.url = F.policy + ' ' + host
          } else if (key === 'smtpHost' && f.message.includes(F.policyMarker)) {
            problems.smtpHost = F.invalidPolicy
          } else problems[key] = fields[key]
        }
        if (showFields(problems)) return
        if (e.status === 409 && original) return await reread()
        if (e.status === 409) {
          showFields({ name: N.duplicate })
          return
        }
      }
      const number = errorRequestId(e)
      setError(
        <>
          {N.saveError} {number && <CopyText value={number} />}
        </>,
      )
    } finally {
      lock.current = false
      if (active.current) setBusy(false)
    }
  }

  const changed = !!address && source?.hasSigningSecret
  const smtpHostChanged =
    isSMTP &&
    !!source?.hasUrl &&
    ((!!smtpHostVal && smtpHostVal.toLowerCase() !== (source.smtpHost ?? '').toLowerCase()) ||
      (!!smtpPortVal && smtpPortVal !== source.smtpPort))
  const smtpAuthChanged =
    isSMTP &&
    !!source?.hasSmtpPassword &&
    (smtpHostChanged ||
      (!clearSmtp && smtpUserVal !== undefined && smtpUserVal !== (source.smtpUsername ?? '')))
  const validate = (name: keyof Draft) => ({
    validator: async () => {
      const problem = draftErrors({ ...form.getFieldsValue(), kind }, list, source)[name]
      if (problem) throw new Error(problem)
    },
  })
  return (
    <FormDrawer
      open
      title={original ? N.edit + msg.common.titleSep + original.name : N.add}
      dirty={dirty}
      submitting={busy}
      error={error}
      onClose={() => {
        if (!lock.current) onClose()
      }}
      submitText={
        conflict === 'failed'
          ? N.retry
          : conflict
            ? N.compare
            : disabling
              ? msg.common.disable
              : C.save
      }
      readOnly={unavailable || conflict === 'removed'}
      danger={!!disabling}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        initialValues={initial}
        disabled={busy || unavailable}
        autoComplete="off"
        scrollToFirstError={{ focus: true }}
        onFinish={submit}
        onFieldsChange={(_, all) =>
          setInvalid(all.filter((f) => f.errors?.length).map((f) => String(f.name[0])))
        }
        onValuesChange={(values) => {
          setDirty(true)
          setError(undefined)
          if ('kind' in values) {
            setSwitched(
              !!(
                form.getFieldValue('url') ||
                form.getFieldValue('signingSecret') ||
                form.getFieldValue('smtpHost') ||
                form.getFieldValue('smtpFrom') ||
                form.getFieldValue('smtpPassword')
              ),
            )
            form.resetFields([
              'url',
              'signingSecret',
              'clearSigningSecret',
              'smtpHost',
              'smtpPort',
              'smtpFrom',
              'smtpToText',
              'smtpUsername',
              'smtpPassword',
              'clearSmtpPassword',
            ])
            form.setFieldValue('smtpTlsMode', 'starttls')
          }
          if ('url' in values || 'smtpHost' in values) setSwitched(false)
          if ('url' in values || 'signingSecret' in values)
            form.setFields([{ name: 'signingSecret', errors: [] }])
          if (
            'smtpHost' in values ||
            'smtpPort' in values ||
            'smtpUsername' in values ||
            'smtpPassword' in values
          ) {
            form.setFields([
              { name: 'smtpPassword', errors: [] },
              { name: 'smtpUsername', errors: [] },
            ])
          }
          if ('purposes' in values) form.setFields([{ name: 'purposes', errors: [] }])
          if ('enabled' in values) {
            form.setFields([{ name: 'name', errors: [] }])
          }
        }}
      >
        {conflict && (
          <Form.Item>
            <Notice type="warning">
              {conflict === 'removed'
                ? N.removed
                : conflict === 'failed'
                  ? N.unavailable
                  : N.conflict}
            </Notice>
          </Form.Item>
        )}
        {unavailable && (
          <Form.Item>
            <Notice type="warning">{F.unavailable}</Notice>
          </Form.Item>
        )}
        {!original && kinds.length > 1 ? (
          <Form.Item name="kind" label={N.kind} required extra={F.hint[kind]}>
            <Select options={kinds.map((value) => ({ value, label: F.kinds[value] }))} />
          </Form.Item>
        ) : (
          <Form.Item label={N.kind} required extra={F.hint[kind]}>
            <b>{F.kinds[kind]}</b>
          </Form.Item>
        )}
        {enabled && switched && (
          <Form.Item>
            <Notice>{isSMTP ? F.smtpSwitched : signed ? F.switched : F.wecomSwitched}</Notice>
          </Form.Item>
        )}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item
          name="name"
          label={N.name}
          required
          rules={[validate('name')]}
          validateTrigger="onBlur"
        >
          <Input
            autoFocus
            disabled={busy || unavailable || !!disabling}
            placeholder={N.nameHint}
            onEnter={(e) => {
              e.preventDefault()
              form.submit()
            }}
          />
        </Form.Item>
        {enabled ? (
          <>
            <Form.Item name="purposes" label={N.purposes} required>
              <CheckboxGroup options={list.purposes.map((value) => ({ value, label: N[value] }))} />
            </Form.Item>
            {isSMTP ? (
              <>
                <Form.Item
                  name="smtpHost"
                  label={F.smtpHost}
                  required
                  validateTrigger="onBlur"
                  rules={[validate('smtpHost')]}
                  extra={invalid.includes('smtpHost') ? undefined : F.smtpHostHint}
                >
                  <Input
                    disabled={busy || unavailable}
                    onEnter={(e) => {
                      e.preventDefault()
                      form.submit()
                    }}
                  />
                </Form.Item>
                <Form.Item
                  name="smtpPort"
                  label={F.smtpPort}
                  required
                  validateTrigger="onBlur"
                  rules={[validate('smtpPort')]}
                  extra={invalid.includes('smtpPort') ? undefined : F.smtpPortHint}
                >
                  <NumberInput min={1} max={65535} disabled={busy || unavailable} />
                </Form.Item>
                <Form.Item name="smtpTlsMode" label={F.smtpTlsMode} required>
                  <Select
                    options={[
                      { value: 'starttls', label: F.smtpTlsModes.starttls },
                      { value: 'tls', label: F.smtpTlsModes.tls },
                      { value: 'none', label: F.smtpTlsModes.none },
                    ]}
                  />
                </Form.Item>
                <Form.Item
                  name="smtpFrom"
                  label={F.smtpFrom}
                  required
                  validateTrigger="onBlur"
                  rules={[validate('smtpFrom')]}
                  extra={invalid.includes('smtpFrom') ? undefined : F.smtpFromHint}
                >
                  <Input
                    disabled={busy || unavailable}
                    onEnter={(e) => {
                      e.preventDefault()
                      form.submit()
                    }}
                  />
                </Form.Item>
                <Form.Item
                  name="smtpToText"
                  label={F.smtpTo}
                  required
                  validateTrigger="onBlur"
                  rules={[validate('smtpToText')]}
                  extra={invalid.includes('smtpToText') ? undefined : F.smtpToHint}
                >
                  <Textarea rows={3} disabled={busy || unavailable} />
                </Form.Item>
                <Form.Item
                  name="smtpUsername"
                  label={F.smtpUsername}
                  extra={invalid.includes('smtpUsername') ? undefined : F.smtpUsernameHint}
                >
                  <Input
                    autoComplete="off"
                    disabled={busy || unavailable || clearSmtp}
                    onEnter={(e) => {
                      e.preventDefault()
                      form.submit()
                    }}
                  />
                </Form.Item>
                <Form.Item
                  name="smtpPassword"
                  label={F.smtpPassword}
                  required={!!smtpAuthChanged}
                  extra={
                    invalid.includes('smtpPassword')
                      ? undefined
                      : source?.hasSmtpPassword
                        ? smtpAuthChanged
                          ? F.smtpPasswordRequired
                          : C.secretHint
                        : F.smtpPasswordHint
                  }
                >
                  <Input
                    type="password"
                    autoComplete="new-password"
                    disabled={busy || unavailable || clearSmtp}
                    onEnter={(e) => {
                      e.preventDefault()
                      form.submit()
                    }}
                  />
                </Form.Item>
                {source?.hasSmtpPassword && !smtpHostChanged && (
                  <Form.Item name="clearSmtpPassword" valuePropName="checked">
                    <Checkbox
                      onChange={(next) => {
                        if (next) {
                          form.setFieldsValue({ smtpPassword: '', smtpUsername: '' })
                        }
                      }}
                    >
                      {F.clearSmtpPassword}
                    </Checkbox>
                  </Form.Item>
                )}
              </>
            ) : (
              <>
                <Form.Item
                  name="url"
                  label={N.address}
                  required={!source?.hasUrl}
                  validateTrigger="onBlur"
                  rules={[validate('url')]}
                  extra={
                    invalid.includes('url')
                      ? undefined
                      : source?.hasUrl
                        ? [source.urlHost, N.keepAddress].join(msg.common.titleSep)
                        : host
                          ? F.domain + ' ' + host
                          : N.addressHint
                  }
                >
                  <Input
                    type="password"
                    autoComplete="off"
                    disabled={busy || unavailable || clear}
                    onEnter={(e) => {
                      e.preventDefault()
                      form.submit()
                    }}
                  />
                </Form.Item>
                {signed && (
                  <Form.Item
                    name="signingSecret"
                    label={N.secret}
                    required={!!changed}
                    dependencies={['url']}
                    extra={
                      invalid.includes('signingSecret')
                        ? undefined
                        : source?.hasSigningSecret
                          ? changed
                            ? N.secretRequired
                            : C.secretHint
                          : kind === 'webhook'
                            ? N.secretHint
                            : F.signing[kind]
                    }
                  >
                    <Input
                      type="password"
                      autoComplete="new-password"
                      disabled={busy || unavailable || clear}
                      onEnter={(e) => {
                        e.preventDefault()
                        form.submit()
                      }}
                    />
                  </Form.Item>
                )}
                {signed && source?.hasSigningSecret && !address && (
                  <Form.Item name="clearSigningSecret" valuePropName="checked">
                    <Checkbox onChange={() => form.setFieldValue('signingSecret', '')}>
                      {N.clear}
                    </Checkbox>
                  </Form.Item>
                )}
              </>
            )}
          </>
        ) : (
          <Notice type="warning">{disabling ? N.disabledHint : N.disabledNew}</Notice>
        )}
      </Form>
    </FormDrawer>
  )
}
