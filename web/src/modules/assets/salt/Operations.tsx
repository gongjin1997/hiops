import { useState } from 'react'
import { useSearchParams } from '@/lib/router'

import { Button, Form, FormDrawer, Hint, Notice, Select } from '@/kit'
import type { SaltBinding, SaltFileRule } from '../api'
import { SaltAccess } from './access'
import { Checks } from './Checks'
import { DispatchDrawer, FileFacts } from './DispatchDrawer'
import { JobDrawer, JobLookup } from './JobDrawer'
import { maxTargets, type Job } from './jobs'
import M from './messages.json'

export function useFileActions(
  env: string,
  rules: SaltFileRule[],
  bindings: SaltBinding[],
  manage: boolean,
  inspect: boolean,
) {
  const [params, setParams] = useSearchParams()
  const [checking, check] = useState<SaltFileRule>()
  const [lookup, search] = useState(false)
  const [initial, accept] = useState<Job>()
  const id = params.get('jobId')
  const version = params.get('ruleVersion')
  const seed =
    version && rules.find((r) => r.ruleVersion === version && r.assetId === params.get('assetId'))
  const binding = checking && bindings.find((b) => b.assetId === checking.assetId)
  const move = (query: Record<string, string>, replace = false) => {
    const next = new URLSearchParams(params)
    for (const key of ['assetId', 'ruleVersion', 'jobId']) next.delete(key)
    for (const [key, value] of Object.entries(query)) next.set(key, value)
    setParams(next, { replace })
  }
  const close = () => {
    accept(undefined)
    move({}, true)
  }
  const open = (jobId: string, job?: Job) => {
    search(false)
    accept(job)
    move({ jobId }, true)
  }
  const panels = (
    <>
      {lookup && manage && <JobLookup close={() => search(false)} open={open} />}
      {id !== null && manage && (
        <SaltAccess env={env} need="manage">
          {(access) => (
            <JobDrawer
              key={id}
              id={id}
              access={access}
              close={close}
              initial={initial?.jobId === id ? initial : undefined}
            />
          )}
        </SaltAccess>
      )}
      {id === null &&
        version &&
        manage &&
        (seed ? (
          <SaltAccess env={env} need="dispatch">
            {(access) => (
              <DispatchDrawer
                key={JSON.stringify(seed)}
                seed={seed}
                access={access}
                onClose={close}
                accepted={(job) => open(job.jobId, job)}
              />
            )}
          </SaltAccess>
        ) : (
          <FormDrawer open readOnly title={M.dispatchTitle} onClose={close} onSubmit={close}>
            <Notice type="warning">{M.changed}</Notice>
          </FormDrawer>
        ))}
      {checking && inspect && (
        <FormDrawer
          open
          readOnly
          size={960}
          title={M.checkTitle}
          onClose={() => check(undefined)}
          onSubmit={() => check(undefined)}
        >
          <SaltAccess env={env} need="inspect">
            {(access) =>
              binding ? (
                <div className="flex flex-col gap-4">
                  <FileFacts file={checking} digest={checking.sha256} />
                  <strong>
                    {binding.hostName} · {binding.hostIp} · {binding.minionId}
                  </strong>
                  <Checks access={access} selected={[binding]} rule={checking} label={M.checkNow} />
                </div>
              ) : (
                <Notice type="warning">{M.changed}</Notice>
              )
            }
          </SaltAccess>
        </FormDrawer>
      )}
    </>
  )
  return {
    panels,
    check,
    dispatch: (file: SaltFileRule) =>
      move({ assetId: file.assetId, ruleVersion: file.ruleVersion }),
    lookup: manage && (
      <Button variant="outline" onClick={() => search(true)}>
        {M.lookup}
      </Button>
    ),
  }
}

export function ReplyDrawer({
  env,
  bindings,
  close,
}: {
  env: string
  bindings: SaltBinding[]
  close: () => void
}) {
  const [ids, select] = useState<string[]>([])
  const selected = bindings.filter((b) => ids.includes(b.assetId))
  return (
    <FormDrawer open readOnly size={960} title={M.replyTitle} onClose={close} onSubmit={close}>
      <SaltAccess env={env} need="inspect">
        {(access) => (
          <>
            <Form>
              <Form.Item
                label={M.reply}
                htmlFor="inspect-minions"
                extra={<Hint>{M.replyHelp}</Hint>}
              >
                <Select
                  id="inspect-minions"
                  multiple
                  max={maxTargets}
                  searchable
                  value={ids}
                  onChange={(next) => select(next.map(String))}
                  options={bindings.map((b) => ({
                    value: b.assetId,
                    label: [b.hostName, b.hostIp, '#' + b.masterId, b.minionId].join(' · '),
                  }))}
                />
              </Form.Item>
            </Form>
            {ids.length === selected.length ? (
              <Checks
                key={JSON.stringify(selected)}
                access={access}
                selected={selected}
                label={M.checkNow}
              />
            ) : (
              <Notice type="warning">{M.changed}</Notice>
            )}
          </>
        )}
      </SaltAccess>
    </FormDrawer>
  )
}
