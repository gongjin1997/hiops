import { useLayoutEffect, useRef, useState } from "react";
import { Button, Form, Select } from "antd";
import { msg } from "@/i18n";
import { HStack, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import type { DictItem } from "../api";
import { check, type Access } from "./access";
import { confirmRows, denied, rejection, type Imported } from "./model";
import { exportBook, importBook, validFile } from "./service";
import L from "./messages.json";

type Props = {
  access: Access;
  disabled: boolean;
  reload: () => Promise<DictItem[]>;
  locate: (id: string) => void;
};
const D = msg.config.dictionary;

export function Workbook({ access, disabled, reload, locate }: Props) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [errors, setErrors] = useState<string[]>([]);
  const [receipt, setReceipt] = useState<Imported[]>();
  const [selected, setSelected] = useState<string>();
  const [file, setFile] = useState<File>();
  const task = useRef<AbortController | null>(null);
  const input = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => () => task.current?.abort(), []);
  const began = () => {
    setBusy(true);
    setError("");
    setErrors([]);
    return (task.current = new AbortController()).signal;
  };
  const done = () => {
    if (task.current?.signal.aborted) return;
    task.current = null;
    setBusy(false);
  };
  const download = async () => {
    if (disabled || task.current) return;
    const signal = began();
    try {
      await exportBook(access, signal);
    } catch (err) {
      if (!signal.aborted) setError(denied(err) ? L.denied : rejection(err).join(" ") || L.exportError);
    } finally { done(); }
  };
  const read = async (items: Imported[], signal: AbortSignal) => {
    const all = await reload();
    check(access, signal, true);
    confirmRows(items, all);
    setSelected(items[0].id);
  };
  const submit = async () => {
    if (task.current || !access.write || selected) return;
    if (!receipt && (!validFile(file) || disabled)) {
      setError(disabled ? L.invalid : L.select);
      input.current?.focus();
      return;
    }
    const signal = began();
    let items = receipt;
    try {
      if (!items) {
        items = await importBook(access, file!, signal);
        setReceipt(items);
        setFile(undefined);
      }
      await read(items, signal);
    } catch (err) {
      if (signal.aborted) return;
      if (denied(err)) {
        setError(L.denied);
        setFile(undefined);
        if (input.current) input.current.value = "";
      } else if (items) setError(L.readback);
      else {
        const lines = rejection(err);
        setErrors(lines);
        setError(lines.length ? L.rejected : L.failed);
        setFile(undefined);
        if (input.current) input.current.value = "";
        input.current?.focus();
      }
    } finally { done(); }
  };
  const close = () => {
    if (task.current) return;
    setOpen(false);
    setReceipt(undefined);
    setSelected(undefined);
    setFile(undefined);
    setErrors([]);
    setError("");
  };
  const blocked = error === L.denied || error === L.failed;
  return <>
    {!open && error && <Notice type="error">{error}</Notice>}
    <Button disabled={disabled || busy} title={L.scope} loading={busy && !open} onClick={() => void download()}>{L.export}</Button>
    {access.write && <Button disabled={disabled || busy} onClick={() => { setError(""); setOpen(true); }}>{L.import}</Button>}
    {open && <FormDrawer open title={L.import + " · " + D.spaces[access.space]} onClose={close}
      onSubmit={() => void submit()} submitting={busy} readOnly={!!selected || blocked} size={480}
      submitText={receipt ? L.again : L.add}>
      <VStack gap={16}>
        {receipt ? (selected && <>
            <Notice type="success">{L.complete} {receipt.length} {L.rows}</Notice>
            <Select aria-label={L.result} showSearch optionFilterProp="label" value={selected} onChange={setSelected}
              options={receipt.map(r => ({ label: [L.row, r.row, L.line, r.code].join(" "), value: r.id }))} />
            <HStack><Button type="primary" disabled={disabled || blocked} onClick={() => {
              if (!access.current()) { setError(L.denied); return; }
              locate(selected);
              close();
            }}>{L.locate}</Button></HStack>
          </>) : <>
          <Notice title={L.help}>{L.scope}</Notice>
          {access.space === "platform" && <Notice type="warning">{D.riskNotice}</Notice>}
          <Form.Item label={L.file} required htmlFor="dictionary-workbook">
            <input id="dictionary-workbook" ref={input} type="file" accept=".xlsx" disabled={busy || blocked}
              onChange={event => {
                const chosen = event.target.files?.[0];
                setFile(chosen);
                setError(validFile(chosen) ? "" : L.select);
                setErrors([]);
              }} />
          </Form.Item>
        </>}
        {error && <Notice type="error" title={error}>
          {errors.map((line, index) => <div key={index}>{line}</div>)}
        </Notice>}
      </VStack>
    </FormDrawer>}
  </>;
}
