import { Button, Flex } from "antd";
import type { RecordView } from "./taskTypes";
import { sealed } from "./destinations";
import L from "./taskMessages.json";
import { DescriptionList, FormDrawer, Notice, SectionTitle, Time } from "@/foundation";

export function PrecheckRecord({ env, record, close, busy, choose }: {
  env: string; record: RecordView; busy: boolean; close: () => void; choose: (id: string) => void;
}) {
  const { check, projects } = record;
  return <FormDrawer open readOnly title={L.record} onClose={close} onSubmit={close}>
    <Flex vertical gap={16}>
      <Notice type="warning">{check.expired ? L.passed : L.failed}</Notice>
      <DescriptionList columns={2} items={[
        { label: L.identity, value: env }, { label: L.product, value: check.product },
        { label: L.version, value: check.versionId }, { label: L.check, value: check.id },
        { label: L.created, value: <Time value={record.createdAt} /> }, { label: L.count, value: record.failedCount },
      ]} />
      <SectionTitle>{L.projects}</SectionTitle>
      {projects.length ? L.choose : L.noMatch}
      {projects.map(project => <Flex gap={8} wrap align="center" key={project.id}>
        <strong>{project.name}</strong><span>{project.id}</span>
        <Button size="small" disabled={busy || sealed(project)} onClick={() => choose(project.id)}>
          {sealed(project) ? L.readOnly : L.open}
        </Button>
      </Flex>)}
    </Flex>
  </FormDrawer>;
}
