import { useState } from "react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Button, Input, Select } from "antd";
import type { ProductVersion, VersionFileCandidate, VersionFileCandidates } from "@/api/schema";
import { Field, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { LinkButton } from "@/components/IconButton/IconButton";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import { readConnections } from "../api";
import M from "../stepMessages.json";
import s from "../apps.module.css";

const C = msg.common;
const nextCursor = (page: { nextCursor?: string }, _: unknown, _last: string, cursors: string[]) =>
  page.nextCursor && !cursors.includes(page.nextCursor) ? page.nextCursor : undefined;

export function ConnectionChoice({ env, value, disabled, onSelect }: {
  env: string; value: string; disabled?: boolean; onSelect: (name: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const enabled = open && !disabled;
  const choices = useInfiniteQuery({
    queryKey: [env, "apps", "connections", enabled ? q : null],
    enabled, gcTime: 0, retry: false, initialPageParam: "",
    queryFn: ({ signal, pageParam }) => readConnections(env, q, pageParam, signal),
    getNextPageParam: nextCursor,
  });
  const items = new Map(choices.data?.pages.flatMap(p => p.items).map(x => [x.name, x]));
  return <Select aria-label={msg.apps.components.connection} disabled={disabled}
    value={value || undefined} placeholder={M.connectionHint}
    onOpenChange={visible => { setOpen(visible); if (!visible) setQ(""); }}
    loading={choices.isFetching} showSearch={{ filterOption: false, onSearch: setQ }}
    notFoundContent={choices.isLoading ? C.loading : choices.isError ? C.errors.readFailed : C.noOptions}
    options={[...items.values()].map(x => ({ value: x.name, label: x.name, disabled: x.disabled }))}
    onSelect={name => { const item = items.get(name); if (item && !item.disabled) onSelect(item.name); }}
    popupRender={menu => <>
      {menu}
      <div onMouseDown={e => e.preventDefault()}>
        {choices.isError ? <LinkButton onClick={() => void choices.refetch()}>{C.retry}</LinkButton> :
          choices.hasNextPage && <LinkButton disabled={choices.isFetching} onClick={() => void choices.fetchNextPage()}>{M.more}</LinkButton>}
      </div>
    </>} />;
}

export type KitSelection = { version: string; item: VersionFileCandidate };
export function KitFiles({ env, selected, select }: {
  env: string; selected?: KitSelection; select: (choice?: KitSelection) => void;
}) {
  const perms = usePermissions(env);
  const permitted = perms.has("delivery.project:read");
  const [version, setVersion] = useState("");
  const [q, setQ] = useState("");
  const path = envApi(env, "/product-versions");
  const versions = useQuery({
    queryKey: [env, "apps", "step-versions"], enabled: permitted, gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.get<{ items: ProductVersion[] }>(path, { query: { limit: 200 }, signal }),
  });
  const files = useInfiniteQuery({
    queryKey: [env, "apps", "step-files", version, q], enabled: !!version && permitted,
    gcTime: 0, retry: false, initialPageParam: "", getNextPageParam: nextCursor,
    queryFn: ({ signal, pageParam }) => api.get<VersionFileCandidates>(path + "/" + enc(version) + "/files", {
      signal, query: { q, limit: 15, cursor: pageParam },
    }),
  });
  const items = new Map(files.data?.pages.flatMap(p => p.items).map(item => [item.relPath, item]));
  if (!permitted) return <Notice type="warning">{M.noAccess}</Notice>;
  return <VStack gap={8}>
    <Field label={M.kitVersion} required>
      <Select aria-label={M.kitVersion} showSearch={{ optionFilterProp: "label" }}
        value={version || undefined} loading={versions.isFetching}
        options={(versions.data?.items ?? []).filter(x => x.id).map(x =>
          ({ value: x.id!, label: [x.product, x.version, x.name].filter(Boolean).join(" · ") || x.id }))}
        onChange={v => { select(undefined); setQ(""); setVersion(v); }} />
    </Field>
    {versions.isError && <Notice type="error" action={<LinkButton onClick={() => void versions.refetch()}>{C.retry}</LinkButton>}>{C.errors.readFailed}</Notice>}
    {version && <>
      <Input aria-label={M.kitSearch} placeholder={M.kitSearch} value={q}
        onChange={e => { select(undefined); setQ(e.target.value); }} />
      <VStack gap={8} className={s.fileChoices}>
        {files.isLoading ? <Sub>{C.loading}</Sub> : !files.isError && !items.size && <Sub>{C.noOptions}</Sub>}
        {[...items.values()].map(item => {
          const invalid = item.disabled || !/^[a-f\d]{64}$/i.test(item.sha256) || item.id !== item.relPath;
          return <div key={item.relPath} className={s.choice}>
            <VStack gap={4}>
              <span>{item.relPath}</span>
              <Sub>{invalid ? item.disabledReason || M.noHash : item.sha256}</Sub>
              {item.sizeBytes != null && <Sub>{item.sizeBytes} {M.bytes}</Sub>}
            </VStack>
            <Button size="small" disabled={invalid} aria-pressed={selected?.item.relPath === item.relPath}
              type={selected?.item.relPath === item.relPath ? "primary" : "default"}
              onClick={() => select({ version, item })}>{M.select}</Button>
          </div>;
        })}
        {files.isError ? <Notice type="error" action={<LinkButton onClick={() => void files.refetch()}>{C.retry}</LinkButton>}>{C.errors.readFailed}</Notice> :
          files.hasNextPage && <Button loading={files.isFetching} onClick={() => void files.fetchNextPage()}>{M.more}</Button>}
      </VStack>
    </>}
    <Sub>{M.versionNote}</Sub>
  </VStack>;
}
