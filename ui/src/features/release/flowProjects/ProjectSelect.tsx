import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Select, Flex } from "antd";
import { msg } from "@/i18n";
import { releaseKeys } from "../api";
import { current, label, page, reason, resolveProject, type Session } from "./lookup";
import M from "./messages.json";
import { Field, Hint } from "@/foundation";

const W = msg.release.workflows;
const C = msg.common;
const fresh = { staleTime: 0, gcTime: 0, retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } as const;

export function ProjectSelect({ session, id, index, error, change }: {
  session: Session; id?: string; index: number; error?: string; change: (value: string) => void;
}) {
  const client = useQueryClient();
  const { env, read, write } = session;
  const enabled = read && write;
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [history, setHistory] = useState<string[]>([]);
  const key = [...releaseKeys.deliveryProjects(env), session.key];
  const list = useQuery({
    ...fresh, enabled: enabled && open,
    queryKey: [...key, "list", open ? [q, history] : null],
    queryFn: ({ signal }) => {
      if (!current(client, session)) throw new Error(M.denied);
      return page(env, q, history, signal);
    },
  });
  const selected = useQuery({
    ...fresh, enabled: enabled && !!id,
    queryKey: [...key, "selected", id],
    queryFn: ({ signal }) => {
      if (!id || !current(client, session)) throw new Error(M.denied);
      return resolveProject(env, id, signal);
    },
  });
  const failure = list.error && reason(list.error);
  const blocked = failure === M.denied || (selected.error && reason(selected.error) === M.denied);
  const data = open && !list.isFetching && !list.error ? list.data : undefined;
  const rows = data?.rows ?? [];
  const back = () => setHistory(history.slice(0, -1));
  const more = () => { if (data?.next) setHistory([...history, data.next]); };
  const feedback = !enabled || blocked ? M.denied : error || (selected.error && reason(selected.error));
  return <div data-project={index}>
    <Field label={W.deliveryProject} required error={feedback}>
      <Select aria-label={W.deliveryProject} disabled={!enabled} allowClear={false}
        value={id && !blocked && enabled ? id : undefined}
        labelRender={() => selected.data && !selected.error ? label(selected.data) : id}
        status={feedback ? "error" : undefined} loading={list.isFetching || selected.isFetching}
        placeholder={M.search} options={rows.map(row => ({ label: label(row), value: row.id }))}
        showSearch={{ filterOption: false, onSearch: raw => { setQ(raw.trim()); setHistory([]); } }}
        onOpenChange={v => { setOpen(v); if (!v) { setQ(""); setHistory([]); } }}
        onSelect={value => {
          if (!current(client, session) || !enabled || !rows.some(r => r.id === value)) return;
          if (value === id) void selected.refetch();
          change(value);
        }}
        onInputKeyDown={event => {
          if (!open || !data) return;
          if (event.key === "PageDown" && data.next) { event.preventDefault(); more(); }
          if (event.key === "PageUp" && history.length) { event.preventDefault(); back(); }
        }}
        notFoundContent={list.isFetching ? C.loading : failure || (q ? M.noMatch : M.empty)}
        popupRender={menu => <>
          {menu}
          <Flex gap={8} wrap align="center" justify="space-between" aria-live="polite" onMouseDown={e => e.preventDefault()}>
            {failure && <Button type="text" size="small" onClick={() => {
              if (failure === M.expired && history.length) setHistory([]);
              else void list.refetch();
            }}>{failure === M.expired ? M.restart : C.retry}</Button>}
            {data && (history.length > 0 || data.next) && <>
              <Button type="text" size="small" disabled={!history.length} onClick={back}>{C.prevPage}</Button>
              <Hint>{C.pageOf(history.length + 1)}</Hint>
              <Button type="text" size="small" disabled={!data.next} onClick={more}>{C.nextPage}</Button>
            </>}
          </Flex>
        </>} />
      {enabled && selected.error && <Button size="small" onClick={() => void selected.refetch()}>{C.retry}</Button>}
    </Field>
  </div>;
}
