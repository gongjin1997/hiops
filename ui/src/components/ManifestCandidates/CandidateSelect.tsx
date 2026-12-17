import { useLayoutEffect, useRef, useState } from "react";
import { Button, Select, Flex } from "antd";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { InvalidSource, type Page, type Request } from "./catalog";
import X from "./candidateMessages.json";
import { Hint } from "@/foundation";

type Option = { label: string; value: string };
type Props<T> = {
  busy?: boolean; label: string; placeholder: string; empty: string; noMatch: string;
  initial: Page<T>; fixed?: T; value?: T; option: (item: T) => Option;
  read: (q: string, cursor: string, request: Request) => Promise<Page<T>>;
  authorized: () => boolean; choose: (value: T) => void; reject: (error: unknown) => void;
};
const C = msg.common;

export function CandidateSelect<T>({ busy, label, placeholder, empty, noMatch, initial, fixed, value, option, read,
  authorized, choose, reject }: Props<T>) {
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState<Page<T> | undefined>(initial);
  const [q, setQ] = useState("");
  const [history, setHistory] = useState<string[]>([]);
  const [error, setError] = useState("");
  const controller = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => controller.current?.abort(), []);

  async function load(query: string, cursors: string[]) {
    if (!authorized()) return;
    controller.current?.abort();
    const active = new AbortController();
    controller.current = active;
    const { signal } = active;
    const current = () => !signal.aborted && authorized();
    setPage(undefined);
    setError("");
    setQ(query);
    setHistory(cursors);
    try {
      const result = await read(query, cursors.at(-1) ?? "", { current, signal });
      if (!current()) return;
      if (result.nextCursor && cursors.includes(result.nextCursor)) setError(X.cursor);
      else setPage(result);
    } catch (reason) {
      if (!current()) return;
      if (isApiError(reason) && reason.status === 400 && reason.details.field === "cursor") setError(X.cursor);
      else if (isApiError(reason) && reason.status === 400 && reason.details.field === "q") setError(X.query);
      else if (reason instanceof InvalidSource || (isApiError(reason) && [400, 401, 403, 404].includes(reason.status))) reject(reason);
      else setError(X.failed);
    }
  }

  const next = page?.nextCursor;
  const back = () => void load(q, history.slice(0, -1));
  const forward = () => { if (next) void load(q, [...history, next]); };
  const loading = open && !page && !error;
  const rows = page && fixed && !q && !history.length ? [fixed, ...page.items] : page?.items ?? [];
  const options = rows.map(option);
  return <Select<Option> aria-label={label} placeholder={placeholder} labelInValue
    value={value ? option(value) : undefined} options={options} loading={loading || busy}
    showSearch={{ filterOption: false, onSearch: text => void load(text.trim(), []) }}
    onOpenChange={visible => {
      setOpen(visible);
      if (visible) { if (!page) void load("", []); }
      else { controller.current?.abort(); setPage(undefined); setError(""); setHistory([]); setQ(""); }
    }}
    onSelect={selected => {
      const row = rows.find(item => option(item).value === selected.value);
      if (row && authorized()) choose(row);
    }}
    onInputKeyDown={e => {
      if (e.currentTarget.getAttribute("aria-expanded") !== "true" || !page) return;
      if (e.key === "PageUp" && history.length) { e.preventDefault(); back(); }
      if (e.key === "PageDown" && next) { e.preventDefault(); forward(); }
    }}
    notFoundContent={loading ? C.loading : error || (q ? noMatch : empty)}
    popupRender={menu => <>
      {menu}
      <Flex gap={8} wrap align="center" justify="space-between" aria-live="polite" onMouseDown={e => e.preventDefault()}>
        {error && error !== X.query && <Button type="text" size="small"
          onClick={() => void load(q, error === X.cursor ? [] : history)}>
          {error === X.cursor ? X.restart : C.retry}
        </Button>}
        {page && (!!history.length || next) && <>
          <Button type="text" size="small" disabled={!history.length} onClick={back}>{C.prevPage}</Button>
          <Hint>{C.pageOf(history.length + 1)}</Hint>
          <Button type="text" size="small" disabled={!next} onClick={forward}>{C.nextPage}</Button>
        </>}
      </Flex>
    </>} />;
}
