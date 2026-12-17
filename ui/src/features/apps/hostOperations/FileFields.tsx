import { useRef } from "react";
import { Button, Dropdown, Flex, Input, Typography, type InputRef } from "antd";
import type { StepInputField, TemplateParam } from "../api";
import { changed, fieldError, text, type Config, type Issue } from "../stepInputs";
import { firstRow, object } from "./declarations";
import { cellIssue, pathField, variable, variables } from "./files";
import M from "./messages.json";
import { Field, Hint, Notice } from "@/foundation";

type CellProps = {
  type: string; params: TemplateParam[]; issues: Issue[]; locked?: boolean;
  index: number; field: StepInputField; row: Config; update: (row: Config) => void;
};

function Cell({ type, params, issues, locked, index, field, row, update }: CellProps) {
  const ref = useRef<InputRef>(null);
  const key = field.key;
  const value = text(row[key]);
  const label = M[key as keyof typeof M];
  const path = "fileParams[" + index + "]." + key;
  const error = fieldError(issues, path) || (row[key] !== undefined && cellIssue(type, key, row[key], field.required, params));
  const write = (v: string) => update(key === "newStr" ? { ...row, newStr: v } : changed(row, key, v));
  const choices = !locked && pathField(key) ? variables(params) : [];
  function insert(name: string) {
    const input = ref.current?.input;
    if (!input || locked) return;
    const start = input.selectionStart ?? value.length;
    const token = variable(name);
    write(value.slice(0, start) + token + value.slice(input.selectionEnd ?? start));
    requestAnimationFrame(() => {
      input.focus();
      input.setSelectionRange(start + token.length, start + token.length);
    });
  }
  return <div data-field={path}>
    <Field label={label} required={field.required && key !== "newStr"} error={error}>
      <Flex gap={8} align="center">
        <Flex vertical gap={16} className="hi-fill">
          <Input ref={ref} aria-label={label + " " + (index + 1)} disabled={locked} status={error ? "error" : undefined}
            placeholder={key === "owner" ? M.ownerHint : key === "mode" ? "0640" : undefined}
            value={value} onChange={e => write(e.target.value)} />
        </Flex>
        {choices.length > 0 && <Dropdown trigger={["click"]} menu={{
          items: choices.map(p => ({ key: p.key, label: (p.label || p.key) + " · " + variable(p.key) })),
          onClick: item => insert(item.key),
        }}><Button size="small">{M.insert}</Button></Dropdown>}
      </Flex>
      {key === "newStr" && <Hint>{M.empty}</Hint>}
    </Field>
  </div>;
}

export function FileFields({ type, value, fields, update, ...rest }: Pick<CellProps, "params" | "issues" | "locked"> & {
  type: string; value: unknown; fields: StepInputField[]; update: (rows: Config[]) => void;
}) {
  if (!Array.isArray(value) || !value.every(object)) return <Notice type="warning">{M.shape}</Notice>;
  const rows: Config[] = value;
  return <Flex vertical gap={12} data-field="fileParams">
    <Hint>{M.hint}</Hint>
    {type === "updatePermissions" && <Hint>{M.pair}</Hint>}
    {fieldError(rest.issues, "fileParams") && <Notice type="error">{fieldError(rest.issues, "fileParams")}</Notice>}
    {rows.map((row, index) => <Flex vertical gap={8} key={index} data-field={"fileParams[" + index + "]"}>
      <Flex gap={8} wrap align="center">
        <Typography.Text strong>{M.row}{index + 1}/ {rows.length}</Typography.Text>
        {!rest.locked && rows.length > 1 && <Button size="small" danger aria-label={M.remove + " " + (index + 1)}
          onClick={() => update(rows.filter((_, i) => i !== index))}>{M.remove}</Button>}
      </Flex>
      {fields.map(f => <Cell {...rest} key={f.key} type={type} field={f} row={row} index={index}
        update={next => update(rows.map((item, i) => i === index ? next : item))} />)}
    </Flex>)}
    {!rest.locked && <Flex gap={8} wrap align="center"><Button disabled={rows.length >= 100}
      onClick={() => update([...rows, firstRow(type)])}>{M.add}</Button></Flex>}
  </Flex>;
}
