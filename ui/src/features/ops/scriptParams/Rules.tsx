import { useRef } from "react";
import { Button, Input } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { issues, maximum, size, type Row } from "./declarations";
import L from "./messages.json";
import s from "./rules.module.css";

export function Rules({ rows, change, tried, busy }: {
  rows: Row[]; change: (next: Row[]) => void; tried: boolean; busy: boolean;
}) {
  const id = useRef(rows.length);
  const errors = issues(rows);
  const patch = (item: Row, update: Partial<Row>) =>
    change(rows.map(row => row === item ? { ...row, ...update } : row));
  return <VStack gap={8}>
    <SectionTitle extra={<HStack>
      <Sub>{rows.length} / {maximum}</Sub>
      <Button size="small" disabled={busy || rows.length >= maximum} icon={<Plus size={14} />}
        onClick={() => change([...rows, { id: id.current++, name: "", expression: "" }])}>{L.add}</Button>
    </HStack>}>{L.title}</SectionTitle>
    <Sub>{rows.length >= maximum && L.maximum}{L.hint}</Sub>
    {!!rows.length && <table className={s.table} aria-label={L.title}>
      <thead><tr><th>{L.name}</th><th>{L.rule}</th><th /></tr></thead>
      <tbody>{rows.map((row, i) => {
        const nameError = (tried || row.name) && errors[i].name;
        const exprError = (tried || row.expression) && errors[i].expression;
        return <tr key={row.id}>
          <td>
            <Input aria-label={L.name + " " + (i + 1)} value={row.name} autoComplete="off" disabled={busy}
              status={nameError ? "error" : undefined} onChange={e => patch(row, { name: e.target.value })} />
            {nameError && <div role="alert">{nameError}</div>}
          </td>
          <td>
            <Input.TextArea aria-label={L.rule + " " + (i + 1)} autoSize={{ minRows: 1, maxRows: 4 }} spellCheck={false}
              disabled={busy} value={row.expression} status={exprError ? "error" : undefined}
              onChange={e => patch(row, { expression: e.target.value })} />
            {exprError ? <div role="alert">{exprError}</div> : <Sub>{size(row.expression)} / 256 {L.unit}</Sub>}
          </td>
          <td><Button type="text" danger icon={<Trash2 size={14} />} disabled={busy}
            aria-label={L.remove + " " + (i + 1)} onClick={() => change(rows.filter(v => v !== row))} /></td>
        </tr>;
      })}</tbody>
    </table>}
  </VStack>;
}
