import { useState } from "react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Button, Input, Select } from "antd";
import type { ProductVersion, VersionFileCandidate, VersionFileCandidates } from "@/api/schema";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { LinkButton } from "@/components/IconButton/IconButton";
import { msg } from "@/i18n";
import { useNavigation, usePermissions } from "@/lib/auth";
import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import D from "./connectionMessages.json";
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
  const nav = useNavigation(env);
  const grants = nav.data?.permissions ?? [];
  const sameEnv = nav.data?.environmentId === env;
  const canRead = !nav.error && (!nav.data?.environmentId || sameEnv) && grants.includes("deploy.template:read");
  const canRegister = sameEnv && !nav.isFetching && grants.includes("env.settings:read") && grants.includes("env.settings:write");
  const enabled = open && !disabled && canRead;
  const choices = useInfiniteQuery({
    queryKey: [env, "apps", "connections", enabled ? q : null],
    enabled, gcTime: 0, retry: false, initialPageParam: "",
    queryFn: async ({ signal, pageParam }) => {
      const page = await readConnections(env, q, pageParam, signal);
      if (!Array.isArray(page?.items) || page.items.some(row => typeof row?.name !== "string" || !row.name.trim()) ||
          (page.nextCursor !== undefined && typeof page.nextCursor !== "string")) throw new Error(C.errors.readFailed);
      return page;
    },
    getNextPageParam: nextCursor,
  });
  const denied = isApiError(choices.error) && [401, 403].includes(choices.error.status);
  const pages = enabled && !choices.error ? choices.data?.pages : undefined;
  const items = new Map(pages?.flatMap(p => p.items).map(x => [x.name, x]));
  // 只有无搜索条件的完整首屏可以判定本环境确无连接。禁用项、分页空页、重读中的旧结果都不算。
  const empty = !q && !choices.isFetching && pages?.length === 1 && !pages[0].items.length && !pages[0].nextCursor;
  const hint = nav.isLoading ? C.loading : nav.error ? C.errors.readFailed : !canRead || denied ? D.denied :
    choices.isFetching ? C.loading : choices.isError ? C.errors.readFailed :
    empty ? (canRegister ? D.empty : D.ask) : q ? C.noMatch : C.noOptions;
  return <Select aria-label={msg.apps.components.connection} disabled={disabled}
    value={value || undefined} placeholder={M.connectionHint}
    onOpenChange={visible => { setOpen(visible); if (!visible) setQ(""); }}
    loading={choices.isFetching} showSearch={{ filterOption: false, onSearch: setQ }}
    notFoundContent={hint}
    options={[...items.values()].map(x => ({ value: x.name, label: x.name, disabled: x.disabled }))}
    onSelect={name => { const item = items.get(name); if (item && !item.disabled) onSelect(item.name); }}
    popupRender={menu => <>
      {menu}
      <div onMouseDown={e => e.preventDefault()}>
        {empty && <HStack gap={12}>
          {canRegister && <a href={`/console/admin/environments/${enc(env)}/database-connections`}
            target="_blank" rel="noopener noreferrer" title={D.newTab}>{D.register}</a>}
          <LinkButton onClick={() => void choices.refetch()}>{D.refresh}</LinkButton>
        </HStack>}
        {choices.isError ? !denied && enabled && <LinkButton onClick={() => void choices.refetch()}>{C.retry}</LinkButton> :
          choices.hasNextPage && <LinkButton disabled={choices.isFetching} onClick={() => void choices.fetchNextPage()}>{M.more}</LinkButton>}
      </div>
    </>} />;
}

export type KitSelection = { version: string; item: VersionFileCandidate };
export function KitFiles({ env, selected, select, validation }: {
  env: string; selected?: KitSelection; select: (choice?: KitSelection) => void;
  validation?: { scope: string; pending: string; blocked: (item: VersionFileCandidate) => string | undefined; note: string };
}) {
  const perms = usePermissions(env);
  const permitted = perms.has("delivery.project:read");
  const [version, setVersion] = useState("");
  const [q, setQ] = useState("");
  const path = envApi(env, "/product-versions");
  const scope = validation ? [validation.scope] : [];
  const versions = useQuery({
    queryKey: [env, "apps", "step-versions", ...scope], enabled: permitted, gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.get<{ items: ProductVersion[] }>(path, { query: { limit: 200 }, signal }),
  });
  const files = useInfiniteQuery({
    queryKey: [env, "apps", "step-files", version, q, ...scope], enabled: !!version && permitted,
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
          const reason = validation?.blocked(item);
          const invalid = !!reason || item.disabled || !/^[a-f\d]{64}$/i.test(item.sha256) || item.id !== item.relPath;
          return <div key={item.relPath} className={s.choice}>
            <VStack gap={4}>
              <span>{item.relPath}</span>
              <Sub>{invalid ? reason || item.disabledReason || M.noHash : item.sha256}</Sub>
              {item.sizeBytes != null && <Sub>{item.sizeBytes} {M.bytes}</Sub>}
            </VStack>
            <Button size="small" disabled={invalid || (!!validation && (versions.isError || files.isError))}
              loading={validation?.pending === item.relPath} aria-pressed={selected?.item.relPath === item.relPath}
              type={selected?.item.relPath === item.relPath ? "primary" : "default"}
              onClick={() => select({ version, item })}>{M.select}</Button>
          </div>;
        })}
        {files.isError ? <Notice type="error" action={<LinkButton onClick={() => void files.refetch()}>{C.retry}</LinkButton>}>{C.errors.readFailed}</Notice> :
          files.hasNextPage && <Button loading={files.isFetching} onClick={() => void files.fetchNextPage()}>{M.more}</Button>}
      </VStack>
    </>}
    <Sub>{validation?.note ?? M.versionNote}</Sub>
  </VStack>;
}
