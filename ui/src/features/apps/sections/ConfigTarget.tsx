import { useEffect, useState } from "react";
import { Button, Input } from "antd";
import { Link } from "react-router";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { LinkButton } from "@/components/IconButton/IconButton";
import { FormModal } from "@/components/Overlay/Forms";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import { envHref } from "@/lib/env";
import { accessDenied, eligible, safeLabel, typeName, problem, sameTarget, useConfigOptions, type ConfigRow, type Label, type Item } from "../configUpdates";
import M from "../configMessages.json";
import s from "./configUpdates.module.css";

const C = msg.common;
type Props = { env: string; scope: string; old?: ConfigRow; deny?: (message: string) => void; onChoose: (item: Item) => void; close: () => void };

export function ConfigTarget({ env, scope, old, deny, onChoose, close }: Props) {
  const [label, setLabel] = useState<Label>();
  const [lq, setLq] = useState("");
  const [q, setQ] = useState("");
  const [selected, setSelected] = useState<string>();
  const [tried, setTried] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const labels = useConfigOptions(scope, env, lq);
  const current = labels.isError ? undefined : labels.data?.pages.flatMap(p => p.items).find(t => t.id === label?.id && t.name === label?.name && safeLabel(t));
  const items = useConfigOptions(scope, env, q, current?.id ?? "");
  const denied = accessDenied(labels.error) ? labels.error : accessDenied(items.error) ? items.error : undefined;
  // 候选翻页期间撤权时，不再沿用已打开步骤的上次成功核对。
  useEffect(() => {
    if (deny && denied) { close(); deny(problem(denied)); }
  }, [close, denied, deny]);
  const target = items.isError ? undefined : items.data?.pages.flatMap(p => p.items).find(t => t.id === selected && "labelId" in t) as Item | undefined;
  const valid = current && target && eligible(target, current.id) && target.labelName === current.name;
  const changed = old && target && !sameTarget(old, target);
  const busy = labels.isFetching || (!!current && items.isFetching);
  const search = (value: string) => { setTried(false); setConfirm(false); setSelected(undefined); setQ(value); };
  const options = (isLabel: boolean) => {
    const list = isLabel ? labels : items;
    const value = isLabel ? lq : q;
    const update = (v: string) => {
      if (isLabel) { setLabel(undefined); setLq(v); search(""); }
      else search(v);
    };
    const choices = new Map<string, Label | Item>();
    for (const page of list.data?.pages ?? []) for (const entry of page.items) choices.set(entry.id, entry);
    const placeholder = isLabel ? M.queryLabel : M.queryItem;
    return <Field label={isLabel ? M.label : M.item} required>
      <Input allowClear aria-label={placeholder} placeholder={placeholder} maxLength={256} value={value}
        onChange={e => update(e.target.value)} />
      {list.isError ? <Notice type="error" action={<LinkButton onClick={() => void list.refetch()}>{C.retry}</LinkButton>}>
        {problem(list.error)}
      </Notice> : list.isLoading ? <Sub>{C.loading}</Sub> : <VStack gap={4} className={s.options}>
        {!choices.size && <Sub>{value ? C.noMatch : isLabel ? M.emptyLabels : M.empty}{" "}
          {value ? <LinkButton onClick={() => update("")}>{M.clearFilter}</LinkButton> :
            <Link target="_blank" rel="noopener" to={envHref(env, "config/items")}>{M.manage}</Link>}</Sub>}
        {[...choices.values()].map(entry => {
          const item = !isLabel && "labelId" in entry ? entry as Item : undefined;
          const disabled = isLabel ? !safeLabel(entry) : !item || !eligible(item, current?.id) || item.labelName !== current?.name;
          const selectedId = isLabel ? current?.id : selected;
          return <button key={entry.id} type="button" aria-pressed={selectedId === entry.id}
            className={s.option} disabled={disabled || busy} onClick={() => {
              setConfirm(false);
              setTried(false);
              if (isLabel) { if (current?.id !== entry.id) { setLabel(entry); search(""); } }
              else setSelected(entry.id);
            }}>
            {entry.name || C.empty}
            {disabled ? <Sub>{M.invalidChoice}</Sub> : item && <Sub>{item.key} · {typeName(item.type)}</Sub>}
          </button>;
        })}
        {list.hasNextPage && <Button loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>{M.more}</Button>}
      </VStack>}
    </Field>;
  };
  const submit = () => {
    if (busy || labels.isError || items.isError || !target || !valid) { setTried(true); return; }
    if (changed && !confirm) { setConfirm(true); return; }
    onChoose(target);
  };
  return <FormModal open width={720} title={M.select} onClose={close} onSubmit={submit}
    submitText={confirm ? M.replace : M.apply} error={tried && !valid ? M.noChoice : undefined}>
    <VStack>
      <Sub>{M.unsupported}</Sub>
      <div className={s.columns}>
        {options(true)}
        {current && !labels.isError ? options(false) : <Sub>{M.noChoice}</Sub>}
      </div>
      {valid && <HStack><span>{current.name}</span><span>{target.name}</span><Sub>{target.key} · {typeName(target.type)}</Sub></HStack>}
      {confirm ? <Notice type="warning">{M.clear}</Notice> : old && <Sub>{M.unchanged}</Sub>}
    </VStack>
  </FormModal>;
}
