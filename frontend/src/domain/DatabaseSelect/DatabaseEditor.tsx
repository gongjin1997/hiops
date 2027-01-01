import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { stepTypesKey } from '@/lib/query/steps'
import { normalizeEnvClass } from '@/lib/env'
import { isApiError, errorRequestId } from '@/lib/request/errors'
import {
  databases,
  fieldName,
  initialFields,
  requestError,
  sslOptions,
  targetChanged,
  writeInput,
  type Detail,
  type Fields,
} from './databaseConnections'
import D from './databaseMessages.json'
import type { DatabaseEnvironment } from './access'
import {
  Button,
  CopyText,
  DescriptionList,
  Disclosure,
  Form,
  FormDrawer,
  Input,
  Notice,
  NumberInput,
  Select,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

interface Props {
  env: DatabaseEnvironment
  original?: Detail
  declaredName?: string
  onClose: () => void
  onSaved: (item: Detail) => void
  onDenied: () => void
}

const required = { required: true, whitespace: true, message: D.required }
const bytes = (s: string) => new TextEncoder().encode(s).length
const check = (valid: boolean, message: string) =>
  valid ? Promise.resolve() : Promise.reject(new Error(message))
const short = (_: unknown, v?: string) =>
  check(!v || (bytes(v.trim()) <= 63 && !/\p{Cc}/u.test(v.trim())), D.textInvalid)
const integer = (value: number, max: number) =>
  Number.isInteger(value) && value >= 1 && value <= max
const advanced = ['sslmode', 'connect_timeout', 'currentSchema']

export function DatabaseEditor({ env, original, declaredName, onClose, onSaved, onDenied }: Props) {
  const client = useQueryClient()
  const [form] = Form.useForm<Fields>()
  const confirm = useConfirm()
  const [base, setBase] = useState(original)
  const [dirty, setDirty] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [requestId, setRequestId] = useState('')
  const [latest, setLatest] = useState<Detail>()
  const [conflict, setConflict] = useState(false)
  const [rebased, setRebased] = useState(false)
  const request = useRef<AbortController | null>(null)
  const inFlight = useRef(false)
  const host = Form.useWatch('host', form)
  const port = Form.useWatch('port', form)
  const sslmode = Form.useWatch('sslmode', form)
  const changed = !!base && host !== undefined && targetChanged(base, { host, port, sslmode })
  useUnsavedGuard(dirty && !busy)
  useEffect(() => {
    const controller = new AbortController()
    request.current = controller
    return () => controller.abort()
  }, [])

  function showField(name: keyof Fields) {
    if (advanced.includes(name)) setExpanded(true)
    requestAnimationFrame(() => form.scrollToField(name, { block: 'center', focus: true }))
  }

  async function reread() {
    const controller = request.current
    if (!base || busy || !controller) return
    setBusy(true)
    try {
      const d = await databases.detail(env.id, base.id, controller.signal)
      if (!controller.signal.aborted) setLatest(d)
    } catch (e) {
      if (controller.signal.aborted) return
      if (isApiError(e) && e.status === 403) onDenied()
      else setError(requestError(e, D.unavailable))
    } finally {
      setBusy(false)
    }
  }

  async function save(fields: Fields) {
    const controller = request.current
    if (inFlight.current || busy || conflict || !controller) return
    inFlight.current = true
    const input = writeInput(declaredName ? { ...fields, name: declaredName } : fields, base)
    try {
      if (base) {
        const renamed = base.name !== input.name
        const accepted = await confirm({
          title: D.confirmTitle,
          okText: D.confirm,
          warning: renamed || !!input.password || rebased,
          productionLabel:
            normalizeEnvClass(env.class) === 'production'
              ? msg.common.productionTarget(env.name)
              : undefined,
          content: (
            <div className="flex flex-col gap-2">
              <strong>
                {env.name} · {base.name} · R{base.revision}
              </strong>
              {renamed && (
                <Notice type="warning">
                  {D.newName} · {input.name}
                  <div>{D.rename}</div>
                </Notice>
              )}
              <span>{input.password ? D.replace : D.keep}</span>
              <span>{D.changed}</span>
            </div>
          ),
        })
        if (!accepted || controller.signal.aborted) return
      }
      setBusy(true)
      setError('')
      setRequestId('')
      // 写入凭据只在本次表单和请求内使用，不交给查询或变更缓存。
      const item = await databases.save(env.id, input, base?.id)
      if (controller.signal.aborted) return
      if (
        !item.id ||
        item.name !== input.name ||
        (base && item.id !== base.id) ||
        item.revision !== (base?.revision ?? 0) + 1
      ) {
        setError(D.notSaved)
        return
      }
      form.resetFields()
      setDirty(false)
      onSaved(item)
      // 同名连接可被多个产品和部署模板直接引用，列表、选择器和规划一起重读。
      for (const queryKey of [
        [env.id, 'database-connections'],
        stepTypesKey(env.id),
        [env.id, 'delivery', 'site-plan'],
        [env.id, 'delivery', 'project'],
        [env.id, 'delivery', 'precheck'],
      ])
        void client.invalidateQueries({ queryKey })
    } catch (e) {
      if (controller.signal.aborted) return
      if (isApiError(e)) {
        if (e.status === 403 || e.status === 401) {
          form.resetFields()
          onDenied()
          return
        }
        if (e.status === 409 && base) {
          setConflict(true)
          form.setFieldValue('password', '')
          return
        }
        if (e.status === 422) {
          const errors = e.fieldErrors.flatMap((f) => {
            const name = fieldName(f.field, input)
            const echoed = input.password && f.message.includes(input.password)
            return name ? [{ name, errors: [echoed ? D.invalidEntry : f.message] }] : []
          })
          if (errors[0]) {
            form.setFields(errors)
            showField(errors[0].name)
            return
          }
        }
        const id = errorRequestId(e)
        if (id && (!input.password || !id.includes(input.password))) setRequestId(id)
      }
      setError(requestError(e, D.notSaved))
    } finally {
      setBusy(false)
      inFlight.current = false
    }
  }

  return (
    <FormDrawer
      open
      title={base ? `${D.edit}“${base.name}”` : D.add}
      onClose={() => {
        if (!busy) onClose()
      }}
      dirty={dirty}
      submitting={busy}
      onSubmit={() => form.submit()}
      submitText={base ? D.save : msg.common.register}
      readOnly={conflict}
      error={
        error && (
          <>
            {error} {requestId && <CopyText value={requestId} />}
          </>
        )
      }
    >
      <div className="flex flex-col gap-4">
        {conflict && (
          <Notice
            type="warning"
            action={
              <Button variant="outline" size="sm" disabled={busy} onClick={() => void reread()}>
                {D.checkLatest}
              </Button>
            }
          >
            {D.conflict}
          </Notice>
        )}
        {latest && (
          <div className="flex flex-col gap-3">
            <strong>
              {D.current} · R{latest.revision}
            </strong>
            <DescriptionList
              columns={2}
              items={[
                { label: D.name, value: latest.name },
                { label: D.dbname, value: latest.dbname },
                { label: D.host, value: latest.host },
                { label: D.port, value: latest.port },
                { label: D.username, value: latest.username },
                { label: D.password, value: latest.hasPassword ? D.set : D.unset },
                { label: D.sslmode, value: initialFields(latest).sslmode },
                { label: D.timeout, value: initialFields(latest).connect_timeout ?? D.default },
                { label: D.schema, value: initialFields(latest).currentSchema ?? D.default },
              ]}
            />
            <Button
              variant="outline"
              onClick={() => {
                setBase(latest)
                setLatest(undefined)
                setConflict(false)
                setRebased(true)
                setError('')
                form.setFieldValue('password', '')
              }}
            >
              {D.useLatest}
            </Button>
            <strong>{D.draft}</strong>
          </div>
        )}
        {rebased && !conflict && <Notice type="warning">{D.rebase}</Notice>}
        <Form
          form={form}
          onKeyDown={(event) => {
            if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 's') {
              event.preventDefault()
              if (!busy && !conflict) form.submit()
            }
          }}
          initialValues={{ name: declaredName, ...initialFields(original) }}
          autoComplete="off"
          disabled={busy}
          onValuesChange={() => {
            setDirty(true)
            setError('')
          }}
          onFinish={save}
          onFinishFailed={({ errorFields }) => {
            const field = errorFields[0]?.name[0]
            if (field) showField(field as keyof Fields)
          }}
        >
          <Form.Item
            name="name"
            label={D.name}
            extra={D.nameHint}
            rules={[
              required,
              {
                validator: (_, value: string) =>
                  check(
                    !value ||
                      (Array.from(value.trim()).length <= 128 &&
                        !/\p{Cc}|\$\{/u.test(value.trim())),
                    D.nameInvalid,
                  ),
              },
            ]}
          >
            <Input readOnly={!!declaredName} autoFocus={!declaredName} />
          </Form.Item>
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="host"
                label={D.host}
                rules={[
                  required,
                  {
                    validator: (_, value: string) =>
                      check(
                        !value ||
                          /^(?:[a-z0-9.-]+|[a-f0-9:.]*:[a-f0-9:.]*:[a-f0-9:.]*)$/i.test(
                            value.trim(),
                          ),
                        D.hostInvalid,
                      ),
                  },
                ]}
              >
                <Input autoFocus={!!declaredName} placeholder={D.hostHint} spellCheck={false} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="port"
                label={D.port}
                rules={[
                  { required: true, type: 'integer', min: 1, max: 65535, message: D.portInvalid },
                ]}
              >
                <NumberInput />
              </Form.Item>
            </div>
          </div>
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="dbname"
                label={D.dbname}
                rules={[
                  required,
                  { validator: short },
                  { pattern: /^[^/\\]+$/, message: D.textInvalid },
                ]}
              >
                <Input spellCheck={false} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="username"
                label={D.username}
                rules={[required, { validator: short }]}
              >
                <Input autoComplete="off" spellCheck={false} />
              </Form.Item>
            </div>
          </div>
          <Form.Item
            name="password"
            label={D.password}
            required={!base || changed}
            dependencies={['host', 'port', 'sslmode']}
            extra={base ? D.targetHint : D.newHint}
            rules={[
              {
                validator: (_, v?: string) => {
                  const requiredNow = !base || targetChanged(base, form.getFieldsValue())
                  if (!v?.trim()) return check(!requiredNow, base ? D.targetHint : D.newPass)
                  return check(
                    bytes(v) <= 4096 && !v.includes('\0') && !/^(?:\*{4,}|•{4,})$/.test(v.trim()),
                    D.passInvalid,
                  )
                },
              },
            ]}
          >
            <Input
              type="password"
              autoComplete="new-password"
              placeholder={!base ? D.newPass : changed ? D.replacePass : D.keepPass}
            />
          </Form.Item>
          <Disclosure label={D.advanced} open={expanded} onOpenChange={setExpanded}>
            <Form.Item
              label={D.sslmode}
              name="sslmode"
              extra={sslmode === 'disable' ? D.sslWarning : D.settingsHint}
            >
              <Select
                options={sslOptions.map((opt) => ({
                  ...opt,
                  label: `${opt.label} · ${opt.value}`,
                }))}
              />
            </Form.Item>
            <div className="grid grid-cols-12 gap-x-6">
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item
                  label={D.timeout}
                  name="connect_timeout"
                  rules={[
                    {
                      validator: (_, v?: number) =>
                        check(v == null || integer(v, 30), D.timeoutInvalid),
                    },
                  ]}
                >
                  <NumberInput placeholder={D.default} />
                </Form.Item>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item
                  label={D.schema}
                  name="currentSchema"
                  rules={[
                    {
                      validator: (_, v?: string) =>
                        check(
                          !v?.trim() || /^[a-z_][a-z0-9_]{0,62}$/i.test(v.trim()),
                          D.schemaInvalid,
                        ),
                    },
                  ]}
                >
                  <Input placeholder={D.default} spellCheck={false} />
                </Form.Item>
              </div>
            </div>
          </Disclosure>
        </Form>
      </div>
    </FormDrawer>
  )
}
