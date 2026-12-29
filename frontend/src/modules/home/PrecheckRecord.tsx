import type { RecordView } from './taskTypes'
import { projectReadOnly } from '@/lib/overview/projectStage'
import L from './taskMessages.json'
import { Button, DescriptionList, FormDrawer, Notice, SectionTitle, Time } from '@/kit'

export function PrecheckRecord({
  env,
  record,
  close,
  busy,
  choose,
}: {
  env: string
  record: RecordView
  busy: boolean
  close: () => void
  choose: (id: string) => void
}) {
  const { check, projects } = record
  return (
    <FormDrawer open readOnly title={L.record} onClose={close} onSubmit={close}>
      <div className="flex flex-col gap-4">
        <Notice type="warning">{check.expired ? L.passed : L.failed}</Notice>
        <DescriptionList
          columns={2}
          items={[
            { label: L.identity, value: env },
            { label: L.product, value: check.product },
            { label: L.version, value: check.versionId },
            { label: L.check, value: check.id },
            { label: L.created, value: <Time value={record.createdAt} /> },
            { label: L.count, value: record.failedCount },
          ]}
        />
        <SectionTitle>{L.projects}</SectionTitle>
        {projects.length ? L.choose : L.noMatch}
        {projects.map((project) => (
          <div className="flex flex-wrap items-center gap-2" key={project.id}>
            <strong>{project.name}</strong>
            <span>{project.id}</span>
            <Button
              variant="outline"
              size="sm"
              disabled={busy || projectReadOnly(project)}
              onClick={() => choose(project.id)}
            >
              {projectReadOnly(project) ? L.readOnly : L.open}
            </Button>
          </div>
        ))}
      </div>
    </FormDrawer>
  )
}
