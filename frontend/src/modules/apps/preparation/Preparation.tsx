import type { ScriptSummary } from '@/api/schema'
import { useState } from 'react'
import { msg } from '@/i18n'
import { declaration, identity } from '@/domain/Scripts/binding'
import { AccountSelect } from '@/domain/AccountSelect/AccountSelect'
import { useRegisteredScripts, useScriptRegistration } from '@/domain/Scripts/registry'
import { ScriptSelect } from '../scripts/ScriptSelect'
import { HostActionNotice } from '../hostOperations/RegistrationGuidance'
import { Button, CheckboxGroup, Field, FormModal, Hint, Notice, Select } from '@/kit'
import { inputs, prepare, targets, type Target } from './draft'
import L from './messages.json'

type Props = {
  env: string
  canPublish: boolean
  onCreate: (draft: ReturnType<typeof prepare>) => void
}

export function Preparation(props: Props) {
  const [open, setOpen] = useState(false)
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Hint>{L.intro}</Hint>
      <Button size="sm" variant="outline" onClick={() => setOpen(true)}>
        {L.start}
      </Button>
      {open && <DraftForm {...props} onClose={() => setOpen(false)} />}
    </div>
  )
}

// 安装和就绪脚本共用同一份登记快照。生成模板可发布到环境，基础软件只选择实例输出。
export function useScriptPair(
  env: string,
  canPublish: boolean,
  outputs?: { label: string; help: string },
) {
  const scripts = useRegisteredScripts(env)
  const canRegister = useScriptRegistration(env)
  const [install, setInstall] = useState<ScriptSummary>()
  const [check, setCheck] = useState<ScriptSummary>()
  const [account, setAccount] = useState('')
  const [published, setPublished] = useState<string[]>([])
  const empty =
    scripts.isSuccess && !scripts.data.some((s) => s.status === 'approved' && !s.digestMismatch)
  const needsAccount = (install && !install.executeUser) || (check && !check.executeUser)
  const read = (s?: ScriptSummary) => {
    if (!s) return { fields: [], error: undefined }
    if (identity(scripts.data?.find((item) => item.id === s.id)) !== identity(s))
      return { fields: [], error: L.changed }
    return declaration(s, env)
  }
  const setup = read(install),
    ready = read(check)
  const checkError = check && check.id === install?.id ? L.distinct : ready.error
  const valid =
    install &&
    check &&
    !setup.error &&
    !checkError &&
    !scripts.isError &&
    !scripts.isFetching &&
    (!needsAccount || account)
  const field = (
    label: string,
    selected: ScriptSummary | undefined,
    choose: (v: ScriptSummary) => void,
    error?: string,
  ) => (
    <Field
      label={label}
      required
      error={error}
      help={selected?.executeUser && L.registered.replace('{name}', selected.executeUser)}
    >
      <ScriptSelect
        env={env}
        value={selected?.id}
        label={label}
        invalid={!!error}
        onSelect={(script) => {
          choose(script)
          setPublished([])
        }}
      />
    </Field>
  )
  const keys =
    install && check && !setup.error && !checkError
      ? inputs(install, check, canPublish ? published : [])
      : []
  const form = (
    <>
      {' '}
      {field(L.install, install, setInstall, setup.error)}
      {field(L.check, check, setCheck, checkError)}
      {needsAccount && (
        <Field label={L.account} required>
          <AccountSelect
            env={env}
            label={L.account}
            value={account || undefined}
            onChange={(v) => setAccount(v ?? '')}
          />
        </Field>
      )}
      {keys.length > 0 && (
        <Field label={L.params}>
          <div className="[overflow-wrap:anywhere]">
            {keys
              .map(({ key, required }) => (required ? '* ' + key : key))
              .join(msg.common.listSep)}
          </div>
        </Field>
      )}
      {keys.length > 0 &&
        ready.fields.length > 0 &&
        (canPublish ? (
          <Field
            label={outputs?.label ?? L.publish}
            help={outputs?.help ?? L.outputs}
            required={!!outputs}
          >
            <CheckboxGroup
              options={ready.fields.map(({ name }) => ({ value: name, label: name }))}
              value={published}
              onChange={(ids) => setPublished(ids.map(String))}
            />
          </Field>
        ) : (
          <Notice>{L.cannotPublish}</Notice>
        ))}
    </>
  )
  return {
    install,
    check,
    account,
    published,
    form,
    valid: !!valid,
    missing: empty && !canRegister,
  }
}

function DraftForm({ env, canPublish, onClose, onCreate }: Props & { onClose: () => void }) {
  const [target, setTarget] = useState<Target>('db')
  const { install, check, account, published, form, valid, missing } = useScriptPair(
    env,
    canPublish,
  )
  return (
    <FormModal
      open
      title={L.title}
      onClose={onClose}
      submitText={L.apply}
      submitDisabled={!valid}
      onSubmit={() => {
        if (!valid || !install || !check) return
        onCreate(prepare(target, install, check, account, canPublish ? published : []))
        onClose()
      }}
    >
      {missing ? (
        <HostActionNotice env={env} body={L.empty} />
      ) : (
        <div className="flex flex-col gap-4">
          <Hint>{L.explain}</Hint>
          <Field
            label={L.kind}
            required
            help={target === 'k8s' ? L.cluster : target === 'db' ? L.database : undefined}
          >
            <Select
              aria-label={L.kind}
              options={targets.map((value) => ({ value, label: L[value] }))}
              value={target}
              onChange={setTarget}
            />
          </Field>
          {form}
        </div>
      )}
    </FormModal>
  )
}
