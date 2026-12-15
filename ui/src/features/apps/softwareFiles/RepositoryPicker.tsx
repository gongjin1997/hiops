import { useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Button, Input } from "antd";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import { envApi } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { api } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import s from "../apps.module.css";
import M from "../stepMessages.json";
import L from "./messages.json";

export type RepositoryChoice = { id: string; sha256: string };
type Candidate = RepositoryChoice & { name: string; sizeBytes: number };
type Page = { items: Candidate[]; nextCursor?: string };

export function validChoice(item: RepositoryChoice | undefined): item is RepositoryChoice {
  return typeof item?.id === "string" && !!item.id && item.id === item.id.trim() && !item.id.includes("\0") &&
    typeof item.sha256 === "string" && /^[a-f\d]{64}$/.test(item.sha256);
}

async function candidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  const page = await api.get<Page>(envApi(env, "/deploy/software-files/candidates"), { query: { q, limit: 20, cursor }, signal });
  if (!Array.isArray(page?.items) || (page.nextCursor !== undefined && typeof page.nextCursor !== "string")) throw new Error(L.bad);
  const items = page.items.map(item => {
    if (!validChoice(item) || typeof item.name !== "string" || !item.name.trim() ||
      !Number.isSafeInteger(item.sizeBytes) || item.sizeBytes < 0 || item.sizeBytes > 32 * 1024 * 1024) throw new Error(L.bad);
    return { id: item.id, name: item.name, sha256: item.sha256, sizeBytes: item.sizeBytes };
  });
  return { items, nextCursor: page.nextCursor };
}

export function RepositoryPicker({ env, scope, chosen, onChange }: {
  env: string; scope: string; chosen?: RepositoryChoice; onChange: (value?: RepositoryChoice) => void;
}) {
  const [q, setQ] = useState("");
  const files = useInfiniteQuery({
    queryKey: [env, "apps", "software-files", scope, q], initialPageParam: "",
    queryFn: ({ pageParam, signal }) => candidates(env, q, pageParam, signal),
    getNextPageParam: (page, _, _cursor, seen) => page.nextCursor && !seen.includes(page.nextCursor) ? page.nextCursor : undefined,
    retry: false, gcTime: 0, refetchOnWindowFocus: false,
  });
  const status = isApiError(files.error) ? files.error.status : undefined;
  const items = new Map(files.data?.pages.flatMap(page => page.items).map(item => [item.id, item]));
  return <VStack gap={8}>
    <Input aria-label={L.search} placeholder={L.search} value={q} allowClear
      onChange={e => { onChange(); setQ(e.target.value); }} />
    <VStack gap={8} className={s.fileChoices}>
      {files.isLoading ? <Sub>{msg.common.loading}</Sub> : files.isError ?
        <Notice type="error" action={status !== 403 && status !== 404 &&
          <Button size="small" onClick={() => void files.refetch()}>{msg.common.retry}</Button>}>
          {status === 403 ? L.denied : status === 404 ? L.gone : L.bad}
        </Notice> :
        !items.size ? <Sub>{q ? L.noMatch : L.empty}</Sub> :
        [...items.values()].map(({ id, name, sha256, sizeBytes }) => {
          const active = chosen?.id === id && chosen.sha256 === sha256;
          return <div className={s.choice} key={id}>
            <VStack gap={4}>
              <span>{name}</span>
              <HStack><Sub>{L.id}{msg.common.colon}{id}</Sub><Sub>{formatNumber(sizeBytes)} {M.bytes}</Sub></HStack>
              <Sub>{L.sha}{msg.common.colon}{sha256}</Sub>
            </VStack>
            <Button size="small" disabled={files.isFetching} aria-pressed={active} type={active ? "primary" : "default"}
              onClick={() => onChange({ id, sha256 })}>{active ? L.selected : M.select}</Button>
          </div>;
        })}
      {!files.isError && files.hasNextPage && <Button loading={files.isFetchingNextPage}
        onClick={() => { onChange(); void files.fetchNextPage(); }}>{M.more}</Button>}
    </VStack>
    <Sub>{L.note}</Sub>
  </VStack>;
}
