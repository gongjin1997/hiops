import { useState } from 'react'

import { msg } from '@/i18n'
import type { RunGroupMember } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import { useVersions } from '../versions/requests'
import V from '../versions/messages.json'
import { TemplatePicker } from './TemplatePicker'
import M from './messages.json'
import { Button, ErrorState, Field } from '@/kit'

const T = msg.apps.templates

/** 组合模板成员的模板和版本：一行两个字段，左边是所选模板和“更换模板”，右边是版本下拉。 */
export function MemberTemplate({
  env,
  member,
  name,
  onChange,
}: {
  env: string
  member: RunGroupMember
  /** 从所选版本读到的模板名 */
  name?: string
  onChange: (choice: Pick<RunGroupMember, 'templateId' | 'templateVersion'>) => void
}) {
  const [open, setOpen] = useState(false)
  const { templateId, templateVersion } = member
  const list = useVersions(env, templateId)
  return (
    <>
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-6 min-w-0 max-md:col-span-12">
          <Field label={T.groupMemberTemplate}>
            <div className="flex min-w-0 flex-[1_1_12rem] items-center gap-2">
              {name && (
                <span className="min-w-0 truncate font-semibold" title={name}>
                  {name}
                </span>
              )}
              <Button variant="outline" onClick={() => setOpen(true)}>
                {templateId ? M.switch : M.choose}
              </Button>
            </div>
          </Field>
        </div>
        <div className="col-span-6 min-w-0 max-md:col-span-12">
          <Field label={T.groupMemberVersion} help={V.groupRule}>
            <VersionSelect
              block
              list={list}
              disabled={!templateId}
              label={V.member + ' ' + member.key}
              version={templateVersion}
              onChange={(value) => onChange({ templateId, templateVersion: value })}
            />
          </Field>
        </div>
      </div>
      {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
      {open && (
        <TemplatePicker
          env={env}
          selected={{ id: templateId }}
          close={() => setOpen(false)}
          apply={({ id, version }) => {
            onChange({ templateId: id, templateVersion: version })
            setOpen(false)
          }}
        />
      )}
    </>
  )
}
