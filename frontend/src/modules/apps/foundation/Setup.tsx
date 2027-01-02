import { useState } from 'react'
import type { FoundationPlan, FoundationSetup, FoundationPreset } from '@/api/schema'
import { AccountSelect } from '@/domain/AccountSelect/AccountSelect'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { Link } from '@/lib/router'
import { Button, Checkbox, Field, FormModal, Hint, Input, Notice, Textarea } from '@/kit'
import { useIntent } from '../intent'
import { useScriptPair } from '../preparation/Preparation'
import { validVersion } from '../versions/requests'
import { setup, setupRefresh, problem } from './api'
import T from './messages.json'

type Props = { env: string; close: () => void; saved: (p: FoundationPlan) => void }

function useSetup({ env, saved }: Props, success: string) {
  const intent = useIntent()
  return useAction((body: FoundationSetup) => setup(env, body, intent.key(env, body)), {
    success,
    invalidate: setupRefresh(env),
    errorToast: false,
    onSuccess: saved,
  })
}

function RegisterLink({ env, scripts = false }: { env: string; scripts?: boolean }) {
  const access = usePermissions(env)
  if (
    !access.has('ops.record:read') ||
    !access.has(scripts ? 'ops.script:write' : 'ops.account:write')
  )
    return null
  return (
    <Button variant="link" asChild>
      <Link to={envHref(env, scripts ? 'ops/scripts' : 'ops/accounts')}>
        {scripts ? T.topScript : T.registerAccount}
      </Link>
    </Button>
  )
}

export function EnablePreset({
  env,
  preset,
  close,
  saved,
  proceed,
}: Props & { preset: FoundationPreset; proceed: boolean }) {
  const [user, setUser] = useState('')
  const act = useSetup({ env, close, saved }, T.setupSuccess)
  return (
    <FormModal
      open
      title={T.setupTitle.replace('{name}', preset.name + ' ' + preset.version)}
      onClose={close}
      submitDisabled={!user}
      submitText={proceed ? T.setupNext : T.setup}
      submitting={act.isPending}
      error={problem(act.error)}
      onSubmit={() => user && act.mutate({ preset: preset.code, executeUser: user })}
    >
      <div className="flex flex-col gap-4">
        <Hint>{preset.description}</Hint>
        <Field required label={T.account} help={T.accountTip}>
          <AccountSelect
            env={env}
            label={T.account}
            value={user || undefined}
            itemDisabled={(item) =>
              preset.requiredUser && item.id !== preset.requiredUser
                ? T.requiredUser.replace('{user}', preset.requiredUser)
                : undefined
            }
            onChange={(v) => setUser(v ?? '')}
          />
        </Field>
        <div>
          <Hint>{T.setupTip}</Hint> <RegisterLink env={env} />
        </div>
      </div>
    </FormModal>
  )
}

export function NewPlan({ env, close, saved }: Props) {
  const [name, setName] = useState('')
  const [ver, setVer] = useState('1.0.0')
  const [description, setDescription] = useState('')
  const [localOnly, setLocalOnly] = useState(true)
  const pair = useScriptPair(env, true, { label: T.publish, help: T.outputs })
  const act = useSetup({ env, close, saved }, T.created)
  const versionOk = validVersion(ver) && validVersion(ver + '.check')
  const checkUsesMedia = pair.check?.platformParams?.includes('HIOPS_ARTIFACT_DIR')
  const valid =
    !checkUsesMedia && !!name.trim() && versionOk && pair.valid && pair.published.length > 0
  const save = () => {
    const { install, check, account, published } = pair
    if (!valid || !install || !check) return
    act.mutate({
      name: name.trim(),
      version: ver,
      description: description.trim(),
      localOnly,
      installScriptId: install.id,
      installRevision: install.revision,
      checkScriptId: check.id,
      checkRevision: check.revision,
      executeUser: account,
      outputs: published,
    })
  }
  return (
    <FormModal
      open
      title={T.custom}
      onClose={close}
      submitText={T.custom}
      submitting={act.isPending}
      error={problem(act.error)}
      width={800}
      dirty={!!(name || pair.install || pair.check || description || ver !== '1.0.0' || !localOnly)}
      submitDisabled={!valid}
      onSubmit={save}
    >
      <div className="flex flex-col gap-4">
        <div>
          <Hint>{T.customHint}</Hint> <RegisterLink env={env} scripts />
        </div>
        {pair.install?.platformParams?.includes('HIOPS_ARTIFACT_DIR') && (
          <Notice>{T.mediaDeclaration}</Notice>
        )}
        {checkUsesMedia && <Notice type="warning">{T.mediaWrongCheck}</Notice>}
        <div className="grid gap-4 md:grid-cols-2">
          <Field label={T.name} required>
            <Input
              aria-label={T.name}
              maxLength={80}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label={T.version} required error={ver && !versionOk ? T.versionHint : undefined}>
            <Input
              aria-label={T.version}
              maxLength={58}
              value={ver}
              onChange={(e) => setVer(e.target.value)}
            />
          </Field>
        </div>
        {pair.missing ? <Notice>{T.missing}</Notice> : pair.form}
        {pair.valid && !pair.published.length && <Hint>{T.selectOutput}</Hint>}
        <Field label={T.range} help={T.limit}>
          <Checkbox checked={localOnly} onChange={setLocalOnly}>
            {T.localOnly}
          </Checkbox>
        </Field>
        <Field label={T.conditions}>
          <Textarea
            aria-label={T.conditions}
            value={description}
            maxLength={1000}
            onChange={(e) => setDescription(e.target.value)}
          />
        </Field>
      </div>
    </FormModal>
  )
}
