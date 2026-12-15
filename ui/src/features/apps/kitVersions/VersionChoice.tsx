import { useLayoutEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, Select } from "antd";
import { Field, HStack, Sub } from "@/components/Layout/Layout";
import { msg } from "@/i18n";
import M from "../stepMessages.json";
import { failure, readVersions, type Option } from "./candidates";
import L from "./messages.json";

const C = msg.common;

export function VersionChoice({ env, scope, selected, change }: {
  env: string; scope: string; selected?: Option; change: (option?: Option) => void;
}) {
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1) ?? "";
  const versions = useQuery({
    queryKey: [env, "apps", "kit-versions", scope, open ? [q, cursor] : null],
    enabled: open, staleTime: 0, gcTime: 0, retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false,
    queryFn: ({ signal }) => readVersions(env, q, cursor, signal),
  });
  const next = versions.data?.next;
  const error = versions.isError ? failure(versions.error) : next && cursors.includes(next) ? L.cursor : undefined;
  const loading = versions.isFetching;
  const options = open && !error && !loading ? versions.data?.options ?? [] : [];
  const previous = () => setCursors(cursors.slice(0, -1));
  const forward = () => { if (next && !error) setCursors([...cursors, next]); };
  const retry = () => {
    if (error === L.cursor && cursor) setCursors([]);
    else void versions.refetch();
  };
  // 检索和翻页只换候选。授权被收回时，已选文件与在途核验也要失效。
  useLayoutEffect(() => {
    if (error === L.denied && selected) change();
  }, [error, selected, change]);

  return <Field label={M.kitVersion} required>
    <Select<Option> aria-label={M.kitVersion} placeholder={L.placeholder} labelInValue
      value={selected} options={options} loading={loading}
      showSearch={{ filterOption: false, onSearch: value => { setQ(value.trim()); setCursors([]); } }}
      onOpenChange={visible => { setOpen(visible); if (!visible) { setQ(""); setCursors([]); } }}
      onSelect={option => {
        const row = options.find(item => item.value === option.value);
        if (row && row.value !== selected?.value) change(row);
      }}
      onInputKeyDown={e => {
        if (!open || loading || error) return;
        if (e.key === "PageDown" && next) { e.preventDefault(); forward(); }
        if (e.key === "PageUp" && cursor) { e.preventDefault(); previous(); }
      }}
      notFoundContent={loading ? C.loading : error || (q ? L.noMatch : L.empty)}
      popupRender={menu => <>
        {menu}
        <HStack justify="between" aria-live="polite" onMouseDown={e => e.preventDefault()}>
          {error ? error !== L.query && <Button type="text" size="small" onClick={retry}>
            {error === L.cursor && cursor ? L.restart : C.retry}
          </Button> : (cursor || next) && <>
            <Button type="text" size="small" disabled={!cursor || loading} onClick={previous}>{C.prevPage}</Button>
            <Sub>{C.pageOf(cursors.length + 1)}</Sub>
            <Button type="text" size="small" disabled={!next || loading} onClick={forward}>{C.nextPage}</Button>
          </>}
        </HStack>
      </>} />
  </Field>;
}
