import { useState } from "react";
import { Button, InputNumber } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { msg } from "@/i18n";
import type { TemplateParam, TemplateStep } from "../api";
import { fieldError, type Config, type Issue } from "../stepInputs";
import { chooseTarget, sameTarget, typeName, updateRows, type ConfigRow, type ConfigState, type Item } from "../configUpdates";
import { ConfigTarget } from "./ConfigTarget";
import { ConfigValue } from "./ConfigValue";
import M from "../configMessages.json";
import s from "./configUpdates.module.css";

type Props = {
  env: string; step: TemplateStep; state: ConfigState; params: TemplateParam[];
  readOnly?: boolean; issues: Issue[]; update: (config: Config) => void;
};
const C = msg.common;

export function ConfigUpdateFields({ env, step, state, params, readOnly, issues, update }: Props) {
  const [editing, setEditing] = useState<number>();
  const confirm = useConfirm();
  const rows = updateRows(step);
  if (!rows) return <Notice type="warning">{M.legacy}</Notice>;
  const error = fieldError(issues, "configs");
  const writable = state.enabled && !readOnly;
  const blocked = !writable || state.busy || state.failed;
  const choose = (item: Item) => {
    if (editing === undefined || blocked) return;
    const next = [...rows];
    const row = chooseTarget(item, rows[editing]);
    if (row !== rows[editing]) {
      next[editing] = row;
      update({ configs: next });
    }
    if (rows[editing]?.pid === item.id) state.retry();
    setEditing(undefined);
  };
  const remove = async (i: number) => {
    if (blocked || !await confirm({ title: M.remove, content: M.atomic, danger: true, okText: C.remove })) return;
    update({ configs: rows.filter((_, n) => i !== n) });
  };
  const last = new Map(rows.map((row, i) => [row.pid, i]));
  const repeated = new Set(rows.filter((r, i) => last.get(r.pid) !== i).map(r => r.pid));
  return <VStack gap={12} data-field="configs">
    <Notice>{M.atomic} {M.policy}</Notice>
    {!writable ? <Sub>{readOnly ? M.protected : M.forbidden}</Sub> :
      <HStack justify="between">
        <Button size="small" icon={<Plus size={14} />} disabled={blocked || rows.length >= 200}
          onClick={() => setEditing(rows.length)}>{M.add}</Button>
        {!!rows.length && <Button size="small" loading={state.busy} onClick={state.retry}>{M.check}</Button>}
      </HStack>}
    {!!error && <Notice type="error">{error}</Notice>}
    {state.failed && <Sub>{M.retryCheck}</Sub>}
    {rows.length >= 200 && <Sub>{M.limit}</Sub>}
    {writable && <Sub>{M.valuesHint} {M.pin}</Sub>}
    {rows.map((row, i) => {
      const number = M.row + " " + (i + 1);
      const path = "configs[" + i + "]";
      const target = state.matches?.get(row.pid);
      const verified = target && sameTarget(row, target);
      const rowError = (key: string) => fieldError(issues, path + "." + key);
      const identityError = fieldError(issues, path, ...["pid","key","name","type"].map(k => path + "." + k));
      const patch = (change: Partial<ConfigRow>) => {
        const value = { ...row, ...change };
        if (value.revision === undefined) delete value.revision;
        update({ configs: rows.map((old, n) => i === n ? value : old) });
      };
      return <div key={i + ":" + row.pid} className={s.row} role="group" aria-label={number} data-field={path}>
        <HStack justify="between">
          <strong>{number}</strong>
          {writable && <HStack>
            <Button size="small" disabled={blocked} onClick={() => setEditing(i)}>{M.change}</Button>
            <Button type="text" size="small" danger disabled={blocked} aria-label={C.remove + number}
              icon={<Trash2 size={14} />} onClick={() => void remove(i)} />
          </HStack>}
        </HStack>
        <div className={s.columns}>
          <div data-field={path + ".confId"}><Field label={M.label} error={rowError("confId")}>
            <span>{verified ? target.labelName : M.unconfirmed}</span>
          </Field></div>
          <div data-field={path + ".pid"}><Field label={M.item} error={identityError}>
            <span>{row.name}</span><Sub>{row.key} · {typeName(row.type)}</Sub>
          </Field></div>
        </div>
        {repeated.has(row.pid) && <Notice type="warning">{M.duplicate} {last.get(row.pid)! + 1} {M.last}</Notice>}
        {writable && !state.busy && !state.failed && !verified && <Notice type="warning">{M.unverified}</Notice>}
        <div className={s.values}>
          <div data-field={path + ".value"}><Field label={M.value} required error={rowError("value")}>
            {!blocked && verified ?
              <ConfigValue env={env} row={row} label={number + " " + M.value} params={params} change={value => patch({ value })} /> :
              <Sub>{state.busy ? M.busy : M.protected}</Sub>}
          </Field></div>
          <div data-field={path + ".revision"}><Field label={M.revision} optional error={rowError("revision")}>
            <InputNumber aria-label={number + " " + M.revision} disabled={blocked || !verified} min={0}
              precision={0} max={Number.MAX_SAFE_INTEGER} value={row.revision ?? null}
              onChange={revision => patch({ revision: revision ?? undefined })} />
          </Field></div>
        </div>
      </div>;
    })}
    {editing !== undefined && !blocked && <ConfigTarget env={env} scope={JSON.stringify([state.context, step.key, editing, rows[editing]?.pid])} old={rows[editing]}
      onChoose={choose} deny={state.deny} close={() => setEditing(undefined)} />}
  </VStack>;
}
