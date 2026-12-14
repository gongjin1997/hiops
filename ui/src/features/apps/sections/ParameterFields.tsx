import { useEffect, useRef, useState } from "react";
import { Button, Checkbox, Input, Select, Switch } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { LinkButton } from "@/components/IconButton/IconButton";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormModal } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import type { TemplateParam } from "../api";
import { booleanValue, paramKind, previewParameters, withDefault } from "../parameters";
import P from "../parameterMessages.json";
import s from "./parameters.module.css";

const E = msg.apps.editor.params;
const C = msg.common;
const kinds = ["string", "host", "bool"];

type ValueProps = {
  env: string; param: TemplateParam; label: string; value?: string; readOnly?: boolean;
  onChange: (value?: string) => void; error?: boolean;
};

export function ParameterValue({ env, param, label, value, readOnly, onChange, error }: ValueProps) {
  const kind = paramKind(param);
  if (kind === "bool") {
    const v = booleanValue(value);
    if (v == null) return (
      <HStack gap={4}>
        {v === null ? <span role="alert" className={s.error}>{P.boolInvalid}</span> : <Sub>{P.unset}</Sub>}
        {!readOnly && <>
          {(["false", "true"] as const).map(option => {
            const title = option === "true" ? C.yes : C.no;
            return <Button key={option} size="small" aria-label={label + C.titleSep + title}
              onClick={() => onChange(option)}>{title}</Button>;
          })}
          {v === null && <LinkButton onClick={() => onChange()}>{C.clear}</LinkButton>}
        </>}
      </HStack>
    );
    return <Switch aria-label={label} checkedChildren={C.yes} unCheckedChildren={C.no}
      checked={v === "true"} disabled={readOnly} onChange={checked => onChange(checked ? "true" : "false")} />;
  }
  if (kind === "host") return (
    <HostPicker env={env} valueKey="hostName" disabled={readOnly} status={error ? "error" : undefined}
      value={value ? value.split(",").map(v => v.trim()).filter(Boolean) : []}
      onChange={hosts => onChange(hosts.join(","))} />
  );
  const Control = param.sensitive || kind === "secret" ? Input.Password : Input;
  return <Control aria-label={label} disabled={readOnly} status={error ? "error" : undefined}
    value={value ?? ""} onChange={e => onChange(e.target.value)} />;
}

type ParamsProps = {
  params: TemplateParam[]; onChange: (next: TemplateParam[]) => void;
};

function BulkParameters({ params, onChange, close }: ParamsProps & { close: () => void }) {
  const [text, setText] = useState("");
  const [accepted, setAccepted] = useState(false);
  const [tried, setTried] = useState(false);
  const { lines, next } = previewParameters(text, params);
  const conflict = lines.some(l => l.replace && !l.issue);
  const apply = () => {
    setTried(true);
    if (!lines.length || lines.some(l => l.issue) || (conflict && !accepted)) return;
    onChange(next);
    close();
  };
  return (
    <FormModal open title={E.bulkTitle} submitText={E.bulkApply} onClose={close} onSubmit={apply}
      error={tried && !lines.length ? P.bulkEmpty : tried && conflict && !accepted ? P.confirm : undefined}>
      <VStack gap={8}>
        <Sub>{E.bulkHint}</Sub>
        <Input.TextArea rows={6} aria-label={E.bulkTitle} value={text} placeholder="APP_PORT=8080"
          onChange={e => { setText(e.target.value); setAccepted(false); setTried(false); }} />
        {!!lines.length && <div className={s.preview}>
          {lines.map(l => <div key={l.line} className={l.issue ? s.error : undefined}>
            {l.line} {P.line} {l.key} {C.titleSep} {l.issue || (l.replace ? P.overwrite : P.newText)}
          </div>)}
        </div>}
        {conflict && <Checkbox checked={accepted} onChange={e => setAccepted(e.target.checked)}>{P.confirm}</Checkbox>}
      </VStack>
    </FormModal>
  );
}

export function ParameterFields({ env, params, onChange, readOnly, error }: ParamsProps & {
  env: string; readOnly: boolean; error: unknown;
}) {
  const [bulk, setBulk] = useState(false);
  const confirm = useConfirm();
  const table = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (error) table.current?.querySelector('[role="alert"]')?.scrollIntoView?.({ block: "center" });
  }, [error]);
  const replace = (idx: number, row: TemplateParam) => onChange(params.map((p, i) => i === idx ? row : p));
  const changeType = async (p: TemplateParam, i: number, type: string) => {
    const incompatible = p.defaultValue && (type === "host" || (type === "bool" && booleanValue(p.defaultValue) == null));
    if (incompatible && !await confirm({ title: P.typeChange, content: P.clearDefault, okText: P.change, warning: true })) return;
    replace(i, incompatible ? withDefault({ ...p, type }) : { ...p, type });
  };
  return (
    <VStack>
      {!readOnly && <HStack>
        <Button type="primary" icon={<Plus size={15} />} onClick={() => onChange([...params, { key: "", type: "string" }])}>{E.add}</Button>
        <Button onClick={() => setBulk(true)}>{E.bulkPaste}</Button>
      </HStack>}
      {!params.length ? <EmptyState title={E.empty} description={E.emptyDesc} /> :
        <div ref={table} className={s.grid}>
          <div className={s.header} aria-hidden>
            <span>{E.cols.key}</span><span>{E.cols.type}</span><span>{E.cols.defaultValue}</span>
            <span>{E.cols.label}</span><span>{P.description}</span><span>{E.cols.required}</span>
            <span>{E.cols.sensitive}</span>{!readOnly && <span>{E.cols.actions}</span>}
          </div>
          {params.map((p, i) => {
            const tag = P.row + " " + (i + 1);
            const kind = paramKind(p);
            const prefix = `parameters[${i}].`;
            const fields = isApiError(error) ? error.fieldErrors.filter(f => f.field.startsWith(prefix)) : [];
            const status = (key: string) => fields.some(f => f.field === prefix + key) ? "error" as const : undefined;
            const update = (patch: Partial<TemplateParam>) => replace(i, { ...p, ...patch });
            return (
              <div key={i} className={s.row} role="group" aria-label={tag}>
                <Input aria-label={E.cols.key} className={s.key} disabled={readOnly} value={p.key}
                  status={status("key")} onChange={e => update({ key: e.target.value })} />
                <Select aria-label={E.cols.type} disabled={readOnly} value={kind} status={status("type")}
                  options={kinds.map(value => ({ value, label: E.types[value] }))}
                  onChange={v => void changeType(p, i, v)} />
                <HStack gap={8}>
                  <ParameterValue env={env} param={p} label={E.cols.defaultValue} readOnly={readOnly}
                    value={p.defaultValue} onChange={value => replace(i, withDefault(p, value))} error={!!status("defaultValue")} />
                  {!readOnly && kind === "bool" && booleanValue(p.defaultValue) != null &&
                    <LinkButton aria-label={P.clear} onClick={() => replace(i, withDefault(p))}>{C.clear}</LinkButton>}
                </HStack>
                <Input aria-label={E.cols.label} disabled={readOnly} status={status("label")}
                  value={p.label ?? ""} onChange={e => update({ label: e.target.value })} />
                <Input aria-label={P.description} disabled={readOnly} status={status("description")}
                  value={p.description ?? ""} onChange={e => update({ description: e.target.value })} />
                <Checkbox aria-label={E.cols.required} disabled={readOnly} checked={!!p.required}
                  onChange={e => update({ required: e.target.checked })} />
                <Checkbox aria-label={E.cols.sensitive} disabled={readOnly} checked={!!p.sensitive}
                  onChange={e => update({ sensitive: e.target.checked })} />
                {!readOnly && <Button type="text" danger icon={<Trash2 size={14} />} aria-label={C.remove + tag}
                  onClick={() => onChange(params.filter((_, idx) => i !== idx))} />}
                {fields.length > 0 && <div className={s.issues}>
                  <Notice type="error">{fields.map(f => f.field + C.titleSep + f.message).join(C.listSep)}</Notice>
                </div>}
              </div>
            );
          })}
        </div>}
      {!readOnly && bulk && <BulkParameters params={params} onChange={onChange} close={() => setBulk(false)} />}
    </VStack>
  );
}
