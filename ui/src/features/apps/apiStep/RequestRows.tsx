import { useRef, type ReactNode } from "react";
import { Button, Input, InputNumber, Select, Switch } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { msg } from "@/i18n";
import { useElementWidth } from "@/lib/compat/useElementWidth";
import type { TemplateParam } from "../api";
import { fieldError, type Issue } from "../stepInputs";
import { managedHeader } from "./rules";
import { bodyTypes, references, type BodyRow, type Pair, type RequestData } from "./input";
import L from "./messages.json";
import s from "./editor.module.css";

export type Options = ReturnType<typeof references>;
export function InsertRef({ name, options, append }: { name: string; options: Options; append: (value: string) => void }) {
  if (!options.length) return null;
  return <Select<string | null> size="small" className={s.full} aria-label={name + " " + L.insert} placeholder={L.insert}
    showSearch={{ optionFilterProp: "label" }} value={null} options={options} onSelect={value => { if (value) append(value); }} />;
}

function Cell({ path, issues, children }: { path: string; issues: Issue[]; children: ReactNode }) {
  const error = fieldError(issues, path);
  return <div data-field={path} className={s.cell}>
    {children}
    {error && <div className={s.error} role="alert">{error}</div>}
  </div>;
}

type Block = "bodyFields" | "receiveParams" | "header" | "successTexts";
type Props = { block: Block; data: RequestData; params: TemplateParam[]; issues: Issue[]; patch: (next: Partial<RequestData>) => void };
const titles = { bodyFields: L.fields, receiveParams: L.receiveParams, header: L.header, successTexts: L.successTexts };
const types = Object.entries(bodyTypes).map(([value, label]) => ({ value, label }));

export function RequestRows({ block, data, params, issues, patch }: Props) {
  const confirm = useConfirm();
  const box = useRef<HTMLDivElement>(null);
  const width = useElementWidth(box);
  const title = titles[block];
  const body = block === "bodyFields";
  const single = block === "successTexts";
  const limit = single ? 16 : body ? 128 : 64;
  const rows: (Pair | BodyRow | string)[] = data[block] ?? [];
  const change = (i: number, next?: Pair | BodyRow | string) => {
    const updated = [...rows];
    if (next === undefined) updated.splice(i, 1);
    else updated[i] = next;
    patch({ [block]: updated.length ? updated : undefined });
  };
  const grid = single ? s.text : body ? s.body : s.pairs;
  const error = fieldError(issues, block, ...(body ? ["body"] : []));
  return <VStack gap={8} className={s.block} data-field={block} ref={box} data-narrow={width && width <= 432 ? "" : undefined}>
    <SectionTitle extra={<Button size="small" disabled={rows.length >= limit || (body && !!data.body)} icon={<Plus size={14} />}
      onClick={() => change(rows.length, single ? "" : body ? { key: "", type: "string", value: "" } : { key: "", value: "" })}>
      {L.add + title}
    </Button>}>{title}</SectionTitle>
    {block === "receiveParams" && !!rows.length && <Sub>{L.changedSource}</Sub>}
    {error && <div role="alert" className={s.error}>{error}</div>}
    {!single && !!rows.length && <div className={grid + " " + s.header}>
      <span>{L.key}</span>{body && <span>{L.type}</span>}<span>{L.value}</span><span />
    </div>}
    {rows.map((row, i) => {
      const name = title + " " + (i + 1);
      const path = block + "[" + i + "]";
      const rowError = fieldError(issues, path);
      const remove = <Button type="text" danger icon={<Trash2 size={14} />} aria-label={msg.common.remove + name}
        onClick={() => change(i)} />;
      if (typeof row === "string") return <div key={path} className={grid}>
        <Cell path={path} issues={issues}><Input aria-label={name} autoComplete="off" value={row} onChange={e => change(i, e.target.value)} /></Cell>
        {remove}
      </div>;
      const keyLabel = name + " " + L.key;
      const valueLabel = name + " " + L.value;
      const typed = "type" in row;
      const refs = references(params, block === "receiveParams" ? data.receiveParams?.slice(0, i) : data.receiveParams);
      const edit = (value: BodyRow["value"]) => {
        if (typed) change(i, { ...row, value });
        else if (typeof value === "string") change(i, { ...row, value });
      };
      const chooseType = async (type: BodyRow["type"]) => {
        if (!typed || type === row.type) return;
        if (row.value !== "" && row.value !== null && !await confirm({ title: L.typeConfirm, okText: L.confirm })) return;
        change(i, { key: row.key, type, value: type === "boolean" ? false : type === "number" ? null : "" });
      };
      return <div key={path} role="group" aria-label={name} data-field={path}>
        <div className={grid}>
          <Cell path={path + ".key"} issues={issues}>
            <Input aria-label={keyLabel} placeholder={L.key} autoComplete="off" value={row.key}
              onChange={e => change(i, { ...row, key: e.target.value })} />
          </Cell>
          {typed && <Cell path={path + ".type"} issues={issues}>
            <Select aria-label={name + " " + L.type} className={s.full} value={row.type}
              options={types} onChange={type => void chooseType(type)} />
          </Cell>}
          <Cell path={path + ".value"} issues={issues}>
            {typed && row.type === "boolean" ?
              <Switch aria-label={valueLabel} checked={row.value === true} checkedChildren="true" unCheckedChildren="false" onChange={edit} /> :
              typed && row.type === "number" ?
                <InputNumber aria-label={valueLabel} className={s.full} value={typeof row.value === "number" ? row.value : null}
                  controls={false} onChange={edit} /> :
              typed && row.type === "ref" ?
                <Select aria-label={valueLabel} className={s.full} options={refs} showSearch={{ optionFilterProp: "label" }}
                  value={row.value || undefined} placeholder={L.chooseRef} notFoundContent={L.noRef} onChange={edit} /> :
                <VStack gap={4}>
                  <Input aria-label={valueLabel} disabled={block === "header" && managedHeader(row.key)} placeholder={L.emptyText} autoComplete="off" value={String(row.value ?? "")}
                    onChange={e => edit(e.target.value)} />
                  {!typed && <InsertRef name={name} options={refs} append={ref => edit(row.value + ref)} />}
                </VStack>}
          </Cell>
          {remove}
        </div>
        {rowError && <div role="alert" className={s.error}>{rowError}</div>}
      </div>;
    })}
  </VStack>;
}
