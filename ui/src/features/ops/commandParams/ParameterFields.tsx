import { Input } from "antd";
import { Field, HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { size, type Row } from "../scriptParams/declarations";
import { textIssue, type Problem } from "./model";
import styles from "./fields.module.css";
import L from "./messages.json";

export function ParameterFields({ fields, values, problem, busy, change }: {
  fields: Row[]; values: ReadonlyMap<string, string>; problem: Problem; busy: boolean;
  change: (key: string, value: string) => void;
}) {
  return <VStack gap={12}>
    <SectionTitle>{L.title}</SectionTitle>
    <Sub>{L.hint}</Sub>
    {problem.message && <Notice type="error">{problem.message}</Notice>}
    {fields.map(({ name, expression }) => {
      const value = values.get(name) ?? "";
      const error = textIssue(value) ?? (problem.fields?.includes(name) ? L.field : undefined);
      return <Field key={name} label={name} error={error}>
        <Input.TextArea aria-label={name} autoComplete="off" spellCheck={false} autoSize={{ minRows: 1, maxRows: 5 }}
          disabled={busy} value={value} status={error ? "error" : undefined} aria-invalid={!!error}
          onChange={event => change(name, event.target.value)} />
        <HStack justify="between">
          <code className={styles.expression}>{expression}</code>
          <Sub>{size(value)} / 2048 {L.unit}</Sub>
        </HStack>
      </Field>;
    })}
  </VStack>;
}
