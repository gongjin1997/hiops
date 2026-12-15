import { useState } from "react";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Input } from "antd";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import { isApiError } from "@/lib/request/errors";
import s from "../apps.module.css";
import M from "../stepMessages.json";
import { candidates, currentSqlScope, type SqlFile } from "./candidates";
import L from "./messages.json";

function failure(error: Error | null) {
  if (!isApiError(error)) return L.invalid;
  switch (error.status) {
    case 400: case 422: return L.query;
    case 403: return L.denied;
    case 404: return L.missing;
    case 409: return L.unavailable;
    default: return L.failed;
  }
}

export function SqlFilePicker({ env, scope, selected, select }: {
  env: string; scope: string; selected?: SqlFile; select: (file?: SqlFile) => void;
}) {
  const client = useQueryClient();
  const [search, setSearch] = useState("");
  const q = search.trim();
  const files = useInfiniteQuery({
    queryKey: [env, "apps", "sql-files", scope, q],
    initialPageParam: "", retry: false, gcTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false,
    queryFn: ({ pageParam, signal }) => candidates(client, env, scope, q, pageParam, signal),
    getNextPageParam: (page, _, _cursor, seen) =>
      page.nextCursor && !seen.includes(page.nextCursor) ? page.nextCursor : undefined,
  });
  const items = files.data?.pages.flatMap(page => page.items) ?? [];
  const conflict = new Set(items.map(item => item.sqlFile)).size !== items.length ||
    new Set(items.map(item => item.path)).size !== items.length;
  const error = conflict ? L.invalid : files.isError ? failure(files.error) : undefined;
  return <VStack gap={8}>
    <Input allowClear aria-label={L.search} placeholder={L.search} value={search}
      onChange={e => { select(); setSearch(e.target.value); }} />
    <VStack gap={8} className={s.fileChoices}>
      {files.isPending ? <Sub>{msg.common.loading}</Sub> : error ?
        <Notice type="error" action={error === L.failed &&
          <Button size="small" onClick={() => { select(); void files.refetch(); }}>{msg.common.retry}</Button>}>{error}</Notice> :
        !items.length && !files.hasNextPage ? <Sub>{q ? L.noMatch : L.empty}</Sub> :
        items.map(file => {
          const active = selected?.sqlFile === file.sqlFile && selected.sha256 === file.sha256;
          return <div className={s.choice} key={file.sqlFile}>
            <VStack gap={4}>
              <HStack><span>{file.path}</span><Sub>{formatNumber(file.sizeBytes)} {M.bytes}</Sub></HStack>
              <Sub>{L.digest}{msg.common.colon}{file.sha256}</Sub>
            </VStack>
            <Button size="small" disabled={files.isFetching} aria-pressed={active} type={active ? "primary" : "default"}
              onClick={() => { if (currentSqlScope(client, env) === scope) select(file); }}>
              {active ? L.selected : M.select}
            </Button>
          </div>;
        })}
      {!error && files.hasNextPage && <Button loading={files.isFetchingNextPage}
        onClick={() => { select(); void files.fetchNextPage(); }}>{M.more}</Button>}
    </VStack>
    <Sub>{L.hint}</Sub>
  </VStack>;
}
