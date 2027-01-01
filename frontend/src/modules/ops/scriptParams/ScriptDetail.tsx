import D from '@/domain/Scripts/messages.json'
// 脚本详情抽屉（页面设计「脚本仓库」）：只读，点脚本名称打开。没有编辑权限的成员也能在这里核对脚本内容和参数。
import { msg } from '@/i18n'
import { ScriptContent } from '@/domain/Scripts/ScriptContent'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import type { OpsScript } from '../api'
import { readRows, type Row } from '@/domain/Scripts/declarations'
import {
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  SectionTitle,
  LOADED,
  Mono,
  Notice,
  Status,
  Tag,
  Time,
} from '@/kit'

const S = msg.ops.scripts

export function ScriptDetail({
  env,
  script,
  close,
}: {
  env: string
  script: OpsScript
  close: () => void
}) {
  const params = readRows(script, env)
  return (
    <FormDrawer open title={script.scriptName} readOnly size={720} onClose={close} onSubmit={close}>
      <div className="flex flex-col gap-4">
        {script.warning && <Notice type="warning">{script.warning}</Notice>}
        <SectionTitle topic="basic">{msg.common.basicInfo}</SectionTitle>
        <DescriptionList
          columns={2}
          items={[
            {
              label: S.type,
              value: (
                <Tag hue={hueOf('script', script.type)}>
                  {labelOf(S.types, script.type, 'ops.scriptType')}
                </Tag>
              ),
            },
            { label: S.cols.status, value: <Status domain="script" value={script.status} /> },
            {
              label: S.execUser,
              value: script.executeUser || undefined,
            },
            { label: S.cols.updatedAt, value: <Time value={script.updatedAt} /> },
            { label: S.description, value: script.scriptDesc, span: 'all' },
            { label: S.cols.digest, value: <CopyText value={script.sha256} />, span: 'all' },
          ]}
        />
        <SectionTitle topic="params">{D.title}</SectionTitle>
        {params ? (
          <DataTable<Row>
            variant="inset"
            query={LOADED}
            rowKey={(r) => r.name}
            data={params}
            empty={{ title: D.none }}
            columns={[
              {
                key: 'name',
                title: D.name,
                width: 200,
                render: (_, r) => <Mono>{r.name}</Mono>,
              },
              { key: 'rule', title: D.rule, render: (_, r) => <Mono>{r.expression}</Mono> },
            ]}
          />
        ) : (
          <Notice type="warning">{D.missing}</Notice>
        )}
        <SectionTitle topic="script">{S.content}</SectionTitle>
        <ScriptContent env={env} script={script} title={S.content} />
      </div>
    </FormDrawer>
  )
}
