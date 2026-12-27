import { useLayoutEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from '@/lib/router'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'

import { Upload } from 'lucide-react'
import { authKeys, loginUrl, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, type DeployTemplate } from '../../api'
import {
  createVersion,
  product,
  useAppId,
  useIntent,
  validVersion,
  versionHref,
  type VersionList,
  type useVersions,
} from '../requests'
import V from '../messages.json'
import { parseTemplate, type Imported } from './parse'
import L from './messages.json'
import { Button, FileButton, Form, FormModal, Hint, Input, Notice, toast } from '@/kit'

type Props = {
  env: string
  record: DeployTemplate
  list: ReturnType<typeof useVersions>
  dirty: boolean
  disabled: boolean
  reload: () => void
}
const identity = (me?: Me) => JSON.stringify([me?.user?.subjectType, me?.user?.id])

export function ImportVersion(props: Props) {
  const app = useAppId(props.env)
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  if (!app || me.error || !props.record.revision || product(props.record)) return null
  const actor = identity(me.data)
  return (
    <ImportAction
      {...props}
      key={JSON.stringify([props.env, app, actor, props.record.id, props.record.revision])}
      app={app}
      actor={actor}
    />
  )
}

function ImportAction({
  env,
  record,
  list,
  dirty,
  disabled,
  reload,
  actor,
  app,
}: Props & { actor: string; app: string }) {
  const client = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const intent = useIntent()
  const [open, setOpen] = useState(false)
  const [file, setFile] = useState<Imported>()
  const [version, setVersion] = useState('')
  const [error, setError] = useState<string>()
  const [locked, setLocked] = useState(false)
  const [saving, setSaving] = useState(false)
  const [reading, setReading] = useState(false)
  const sequence = useRef(0)
  const busy = useRef(false)
  const { id, name, revision, version: baseVersion } = record
  useLayoutEffect(
    () => () => {
      sequence.current++
    },
    [],
  )

  function authorized() {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    const me = client.getQueryState<Me>(authKeys.me)
    return (
      !nav?.error &&
      nav?.data?.environmentId === env &&
      nav.data.permissions.includes('deploy.template:write') &&
      !envs?.error &&
      envs?.data?.find((e) => e.id === env)?.appId === app &&
      !me?.error &&
      identity(me?.data) === actor
    )
  }

  function close() {
    if (busy.current) return
    sequence.current++
    setOpen(false)
    setFile(undefined)
    setVersion('')
    setReading(false)
    setError(undefined)
    setLocked(false)
    intent.reset()
  }

  async function choose(selected?: File) {
    if (!selected || locked || busy.current || !authorized()) return
    const token = ++sequence.current
    setReading(true)
    setFile(undefined)
    setError(undefined)
    setVersion('')
    try {
      const text = await selected.text()
      if (token !== sequence.current || !authorized()) return
      const data = parseTemplate(text)
      setFile(data)
      setVersion(data.version)
    } catch (e) {
      if (token === sequence.current)
        setError(
          e instanceof Error && [L.legacy, L.invalidParams, L.unsafe, V.common].includes(e.message)
            ? e.message
            : L.invalid,
        )
    } finally {
      if (token === sequence.current) setReading(false)
    }
  }

  function lock(reason: string) {
    setError(reason)
    setLocked(true)
  }

  async function submit() {
    if (!open || busy.current || reading || locked || dirty || !authorized()) return
    if (!file) {
      setError((previous) => previous ?? L.required)
      return
    }
    const cached = client.getQueryState<VersionList>([
      ...appsKeys.template(env, id),
      app,
      'versions',
    ])
    const current = cached?.data
    if (
      disabled ||
      !revision ||
      cached?.error ||
      cached?.fetchStatus !== 'idle' ||
      current?.templateId !== id ||
      current.currentVersion !== baseVersion ||
      current.revision !== revision ||
      !current.items.some(
        (v) => v.current && v.version === baseVersion && v.revision === revision && !product(v),
      )
    ) {
      lock(V.stale)
      return
    }
    if (!validVersion(version)) {
      setError(V.invalid)
      return
    }
    if (current.items.some((v) => v.version === version)) {
      setError(V.duplicate)
      return
    }
    const edit = {
      name,
      version,
      baseVersion,
      expectedRevision: revision,
      steps: file.steps,
      parameters: file.parameters,
      description: file.description,
    }
    const token = ++sequence.current
    busy.current = true
    setSaving(true)
    setError(undefined)
    try {
      const result = await createVersion(env, id, edit, intent.key(env, app, id, edit), {
        expectedStatus: 201,
        skipAuthRedirect: true,
      })
      if (token !== sequence.current || !authorized()) return
      if (result.name !== name || result.revision === revision || product(result)) {
        lock(L.failed)
        return
      }
      void client.invalidateQueries({ queryKey: appsKeys.template(env, id), refetchType: 'none' })
      void client.invalidateQueries({ queryKey: appsKeys.templates(env), refetchType: 'none' })
      void toast.success(L.success)
      void navigate(versionHref(env, id, version), { replace: true })
    } catch (e) {
      if (token !== sequence.current || !authorized()) return
      if (isApiError(e) && e.status === 401)
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      else if (isApiError(e) && e.status === 409) {
        if (e.message.includes(V.duplicateCode)) setError(V.duplicate)
        else lock(V.stale)
      } else if (isApiError(e) && (e.status === 403 || e.status === 404)) lock(L.denied)
      else if (isApiError(e) && (e.status === 400 || e.status === 422)) {
        const field = e.fieldErrors.find((f) =>
          /^steps\[\d+\]\.(?:config\.)?(?:fileParams\[\d+\]\.)?(?:hosts|execUser|fileParams|filePath|srcPath|destPath|oldStr|newStr|mode|owner|userName|groupName|gid|password)$/.test(
            f.field,
          ),
        )
        setError(
          e.fieldErrors.some((f) => f.field === 'version')
            ? V.invalid
            : field
              ? L.reject + ' · ' + field.field
              : L.reject,
        )
      } else lock(L.failed)
    } finally {
      busy.current = false
      if (token === sequence.current) setSaving(false)
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button
        variant="outline"
        disabled={disabled || dirty || !!list.error || list.isFetching}
        onClick={() => setOpen(true)}
      >
        <Upload />
        {L.title}
      </Button>
      {dirty && <Hint>{L.dirty}</Hint>}
      {open && (
        <FormModal
          open
          title={L.title}
          onClose={close}
          readOnly={locked}
          submitting={saving}
          submitText={L.submit}
          onSubmit={() => void submit()}
        >
          <div className="flex flex-col gap-3">
            <Notice>{L.info}</Notice>
            <div className="flex flex-wrap items-center gap-2">
              {L.target} <strong>{name}</strong>
              {L.from} <strong>{baseVersion}</strong>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <FileButton
                inputLabel={L.file}
                accept=".json,application/json"
                disabled={saving || locked}
                loading={reading}
                onPick={(f) => void choose(f)}
              >
                {file ? L.change : L.pick}
              </FileButton>
              {file && (
                <Hint>
                  {L.summary
                    .replace('{steps}', String(file.steps.length))
                    .replace('{params}', String(file.parameters.length))}
                </Hint>
              )}
            </div>
            <Form component={false}>
              <Form.Item label={V.branchName} htmlFor="import-version" required>
                <Input
                  id="import-version"
                  value={version}
                  disabled={!file || reading || saving || locked}
                  onChange={(e) => {
                    setVersion(e.target.value)
                    setError(undefined)
                  }}
                />
              </Form.Item>
            </Form>
            {error && (
              <Notice
                type="error"
                action={
                  locked && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        close()
                        reload()
                      }}
                    >
                      {L.reload}
                    </Button>
                  )
                }
              >
                {error}
              </Notice>
            )}
          </div>
        </FormModal>
      )}
    </div>
  )
}
