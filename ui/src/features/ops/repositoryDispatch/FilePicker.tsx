import { useLayoutEffect, useState } from "react";
import { Button, Input, Flex } from "antd";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import { candidates, currentScope, type FileChoice } from "./repository";
import L from "./messages.json";
import s from "./picker.module.css";
import { FormDrawer, Hint, Notice, OptionCards } from "@/foundation";

const C = msg.common;

export function FileSummary({ file }: { file: FileChoice }) {
  return <Flex vertical gap={4} className={s.summary}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <strong>{file.name}</strong>
      <Hint>{formatNumber(file.sizeBytes)} {L.bytes}</Hint>
    </Flex>
    <Hint>{L.id}{C.colon}{file.id}</Hint>
    <span className={s.digest}>{L.digest}{C.colon}{file.sha256}</span>
  </Flex>;
}

export function FilePicker({ env, scope, close, apply, denied }: {
  env: string; scope: string; close: () => void; apply: (file: FileChoice) => void; denied: () => void;
}) {
  const client = useQueryClient();
  const [term, setTerm] = useState("");
  const [history, setHistory] = useState<string[]>([]);
  const [picked, setPicked] = useState<FileChoice>();
  const q = term.trim();
  const cursor = history.at(-1) ?? "";
  const list = useQuery({
    queryKey: [env, "ops", "dispatch-repository", scope, q, cursor],
    queryFn: ({ signal }) => candidates(client, env, scope, q, cursor, signal),
    gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false,
  });
  const next = list.data?.nextCursor;
  const error = next && history.includes(next) ? L.cursor : list.error?.message;
  const files = error || list.isFetching ? [] : list.data?.items ?? [];
  const selected = files.find(item => item.id === picked?.id && item.sha256 === picked.sha256);
  const go = (cursors: string[]) => { setPicked(undefined); setHistory(cursors); };
  useLayoutEffect(() => { if (error === L.denied) denied(); }, [error, denied]);
  const confirm = () => {
    if (selected && currentScope(client, env) === scope) apply(selected);
  };
  return <FormDrawer open readOnly title={L.title} onClose={close} onSubmit={confirm} cancelText={C.cancel}
    extraFooter={<Button type="primary" disabled={!selected} onClick={confirm}>{L.apply}</Button>}>
    <Flex vertical gap={12}>
      <Hint>{L.hint}</Hint>
      <Input aria-label={L.search} placeholder={L.search} allowClear value={term}
        onChange={e => { setTerm(e.target.value); go([]); }} />
      {list.isFetching ? <Hint>{C.loading}</Hint> : error ?
        <Notice type="error" action={error !== L.query && error !== L.denied &&
          <Button size="small" onClick={() => error === L.cursor && cursor ? go([]) : void list.refetch()}>
            {error === L.cursor && cursor ? L.restart : C.retry}
          </Button>}><span>{error}</span></Notice> :
        !files.length ? <Notice>{q ? L.noMatch : L.empty}</Notice> :
        <div key={JSON.stringify([q, cursor])} className={s.list}>
          <OptionCards columns={1} label={L.title} value={selected?.id}
            onChange={id => { const file = files.find(f => f.id === id); if (file) setPicked(file); }}
            options={files.map(file => ({ value: file.id, title: <FileSummary file={file} /> }))} />
        </div>}
      {!error && (cursor || next) && <Flex gap={8} wrap align="center" justify="space-between" aria-live="polite">
        <Button size="small" disabled={!cursor || list.isFetching} onClick={() => go(history.slice(0, -1))}>{C.prevPage}</Button>
        <Hint>{C.pageOf(history.length + 1)}</Hint>
        <Button size="small" disabled={!next || list.isFetching} onClick={() => next && go([...history, next])}>{C.nextPage}</Button>
      </Flex>}
    </Flex>
  </FormDrawer>;
}
