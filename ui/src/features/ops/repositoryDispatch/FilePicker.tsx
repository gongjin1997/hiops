import { useLayoutEffect, useState } from "react";
import { Button, Input } from "antd";
import { CheckCircle2, Circle } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import { candidates, currentScope, type FileChoice } from "./repository";
import L from "./messages.json";
import s from "./picker.module.css";

const C = msg.common;

export function FileSummary({ file }: { file: FileChoice }) {
  return <VStack gap={4} className={s.summary}>
    <HStack justify="between">
      <strong>{file.name}</strong>
      <Sub>{formatNumber(file.sizeBytes)} {L.bytes}</Sub>
    </HStack>
    <Sub>{L.id}{C.colon}{file.id}</Sub>
    <span className={s.digest}>{L.digest}{C.colon}{file.sha256}</span>
  </VStack>;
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
    <VStack gap={12}>
      <Sub>{L.hint}</Sub>
      <Input aria-label={L.search} placeholder={L.search} allowClear value={term}
        onChange={e => { setTerm(e.target.value); go([]); }} />
      {list.isFetching ? <Sub>{C.loading}</Sub> : error ?
        <Notice type="error" action={error !== L.query && error !== L.denied &&
          <Button size="small" onClick={() => error === L.cursor && cursor ? go([]) : void list.refetch()}>
            {error === L.cursor && cursor ? L.restart : C.retry}
          </Button>}><span>{error}</span></Notice> :
        !files.length ? <Notice>{q ? L.noMatch : L.empty}</Notice> :
        <div key={JSON.stringify([q, cursor])} className={s.list}>
          {files.map(file => {
            const active = selected?.id === file.id;
            const Icon = active ? CheckCircle2 : Circle;
            return <button key={file.id} className={s.row} type="button" aria-pressed={active}
              onClick={() => setPicked(file)}>
              <Icon size={16} aria-hidden />
              <FileSummary file={file} />
            </button>;
          })}
        </div>}
      {!error && (cursor || next) && <HStack justify="between" aria-live="polite">
        <Button size="small" disabled={!cursor || list.isFetching} onClick={() => go(history.slice(0, -1))}>{C.prevPage}</Button>
        <Sub>{C.pageOf(history.length + 1)}</Sub>
        <Button size="small" disabled={!next || list.isFetching} onClick={() => next && go([...history, next])}>{C.nextPage}</Button>
      </HStack>}
    </VStack>
  </FormDrawer>;
}
