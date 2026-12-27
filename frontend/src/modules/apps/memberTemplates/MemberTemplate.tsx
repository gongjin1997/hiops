import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { VersionSelect } from '../versions/VersionControls'
import {
  hasRevision,
  templateOptions,
  useAppId,
  useVersions,
  validVersion,
} from '../versions/requests'
import V from '../versions/messages.json'
import { MemberPicker } from './MemberPicker'
import type { DraftMember } from './draft'
import M from './messages.json'
import s from './memberTemplates.module.css'
import { Button, ErrorState, Field, Notice } from '@/kit'

type Props = {
  env: string
  member: DraftMember
  onChange: (value: DraftMember) => void
  onEdit: () => void
}
const T = msg.apps.templates

/** 运行组成员的模板和版本：一行两个字段，左边是所选模板和“更换模板”，右边是版本下拉。 */
export function MemberTemplate({ env, member, onChange, onEdit }: Props) {
  // 仅手动切换模板或版本算作编辑。读到初始版本、模板名和修订只回填显示。
  const select = (value: DraftMember) => {
    onEdit()
    onChange(value)
  }
  const [open, setOpen] = useState(false)
  const list = useVersions(env, member.templateId)
  const current = list.data?.currentVersion
  const version = member.templateVersion
  const chosen = list.data?.items.find((v) => v.version === version)
  const unavailable =
    !!version && (list.isError || list.isFetching || !chosen || chosen.revision !== member.revision)
  // 编辑已保存的运行组时成员只有模板编号和版本号：模板名从该版本读，抽屉里显示
  const app = useAppId(env)
  const named = useQuery({
    ...templateOptions(env, app, member.templateId, { version }),
    enabled: !!member.templateId && !!version && !member.label,
  })
  useEffect(() => {
    // 仅新成员首次使用版本表的当前版本，编辑已有选择不走默认值。
    if (
      version === undefined &&
      !list.isFetching &&
      list.isSuccess &&
      typeof current === 'string' &&
      validVersion(current) &&
      hasRevision(list.data.revision)
    ) {
      onChange({ ...member, templateVersion: current, revision: list.data.revision })
    } else if (
      version &&
      member.revision === undefined &&
      !list.isFetching &&
      list.isSuccess &&
      hasRevision(chosen?.revision)
    ) {
      // 已保存的成员固定的是版本号：首次读到版本表时记下该版本此刻的修订，之后再变就提示重新选择。
      onChange({ ...member, revision: chosen.revision })
    } else if (!member.label && named.data?.name) {
      onChange({ ...member, label: named.data.name })
    } else if (unavailable !== !!member.unavailable) {
      onChange({ ...member, unavailable })
    }
  }, [
    current,
    version,
    member,
    list.isFetching,
    list.isSuccess,
    list.data,
    onChange,
    unavailable,
    chosen,
    named.data,
  ])

  return (
    <>
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-6 min-w-0">
          <Field label={T.groupMemberTemplate}>
            <div className="flex min-w-0 flex-[1_1_12rem] items-center gap-2">
              {member.label && (
                <span className={s.name} title={member.label}>
                  {member.label}
                </span>
              )}
              <Button variant="outline" onClick={() => setOpen(true)}>
                {member.templateId ? M.change : M.choose}
              </Button>
            </div>
          </Field>
        </div>
        <div className="col-span-6 min-w-0">
          <Field label={T.groupMemberVersion} help={V.groupRule}>
            <VersionSelect
              block
              list={list}
              label={V.member + ' ' + member.key}
              version={version}
              onChange={(value) =>
                select({
                  ...member,
                  templateVersion: value,
                  revision: list.data?.items.find((v) => v.version === value)?.revision,
                })
              }
            />
          </Field>
        </div>
      </div>
      {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
      {list.isSuccess &&
        !list.isFetching &&
        (!list.data.items.length ||
          (version &&
            (!chosen ||
              (member.revision !== undefined && chosen.revision !== member.revision)))) && (
          <Notice>{M.changed}</Notice>
        )}
      {open && (
        <MemberPicker
          env={env}
          member={member}
          cancel={() => setOpen(false)}
          confirm={(row) => {
            select({
              ...member,
              templateId: row.id,
              templateVersion: row.version,
              revision: row.revision,
              label: row.name,
              unavailable: false,
            })
            setOpen(false)
          }}
        />
      )}
    </>
  )
}
