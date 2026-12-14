import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router";
import { Input, Select } from "antd";
import { Check } from "lucide-react";
import type { AccountCandidateItem } from "@/api/schema";
import { CopyText } from "@/components/Display/Display";
import { LinkButton } from "@/components/IconButton/IconButton";
import { HStack, VStack } from "@/components/Layout/Layout";
import { useConfirm, type ConfirmOptions } from "@/components/Overlay/Confirm";
import { useUnsavedGuard } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { candidates as C } from "@/i18n/zh-CN/features/candidates";
import { usePermissions } from "@/lib/auth";
import { envHref } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { ApiError, isApiError } from "@/lib/request/errors";
import { readAccountCandidates, type KernelRun } from "./api";
import s from "./ops.module.css";

const T = msg.ops.accountChoice;
export type Choice = Pick<AccountCandidateItem, "id" | "name">;

function accessError(e: unknown) {
  if (isApiError(e) && e.status === 403) return T.denied;
  if (isApiError(e) && e.status === 404) return T.missing;
}

function label({ name, id }: Choice) {
  return name?.trim() && name !== id ? `${name} (${id})` : id;
}

// 搜索也会命中说明和别名。同一用户名在不同搜索下可能有不同的展示名。
export async function verifyAccount(env: string, id: string, signal: AbortSignal) {
  const seen = new Set<string>();
  let cursor = "";
  do {
    seen.add(cursor);
    const page = await readAccountCandidates(env, id, cursor, signal);
    signal.throwIfAborted();
    const item = page.items.find(row => row.id === id);
    if (item && !item.disabled) return;
    if (item) break;
    cursor = page.nextCursor || "";
  } while (cursor && !seen.has(cursor));
  throw new ApiError(422, T.invalid, "VALIDATION_FAILED", { field: "executeUser" });
}

function match(text: string, q: string) {
  const start = q ? text.toLowerCase().indexOf(q.toLowerCase()) : -1;
  return start < 0 ? text : <>{text.slice(0, start)}<strong>{text.slice(start, start + q.length)}</strong>{text.slice(start + q.length)}</>;
}

export function AccountSelect({ env, value, onChange, invalid, onInvalid, busy, required }: {
  required?: { invalid: string; accepts: (id: string) => boolean };
  env: string; value?: Choice; onChange: (v?: Choice) => void;
  invalid?: string; onInvalid: (problem: string) => void; busy: boolean;
}) {
  const perms = usePermissions(env);
  const allowed = !perms.error && perms.has("ops.record:read");
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  const term = search.trim();
  useEffect(() => {
    const timer = setTimeout(() => setQ(term), 200);
    return () => clearTimeout(timer);
  }, [term]);

  const enabled = open && allowed && q === term;
  const queryKey = [env, "ops", "accountCandidates", enabled ? q : null];
  const list = useInfiniteQuery({
    queryKey, enabled, gcTime: 0, retry: false,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => readAccountCandidates(env, q, pageParam, signal),
    getNextPageParam: (page, _pages, _cursor, used) =>
      page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined,
  });
  const denied = allowed ? accessError(list.error) : T.denied;
  const expired = list.isFetchNextPageError && isApiError(list.error) && list.error.status === 400;
  const loading = !enabled || list.isPending || list.isRefetching;
  const byId = new Map<string, AccountCandidateItem>();
  if (!denied && !loading && !expired) {
    for (const page of list.data?.pages ?? []) {
      for (const item of page.items) {
        if (!item.id?.trim()) continue;
        byId.set(item.id, required && !required.accepts(item.id)
          ? { ...item, disabled: true, disabledReason: required.invalid } : item);
      }
    }
  }
  const disabled = value && byId.get(value.id)?.disabled;
  useEffect(() => {
    if (value && (denied || disabled)) onInvalid(denied || required?.invalid || T.invalid);
  }, [denied, disabled, value, onInvalid, required]);

  const options = Array.from(byId.values(), item => ({
    value: item.id, label: label(item), disabled: item.disabled,
    note: item.disabled ? item.disabledReason || C.unavailable : item.description,
  }));
  const more = () => {
    if (list.hasNextPage && !list.isFetching) void list.fetchNextPage({ cancelRefetch: false });
  };
  const retry = () => {
    if (expired) void client.resetQueries({ queryKey, exact: true });
    else if (list.isFetchNextPageError) more();
    else void list.refetch({ cancelRefetch: false });
  };
  const clearSearch = () => { setSearch(""); setQ(""); };
  const requestId = isApiError(list.error) ? list.error.details.requestId ?? list.error.body.requestId : undefined;
  const empty = denied || (loading ? msg.common.loading : expired ? T.expired : list.isError ? T.failed : q ? T.noMatch : T.empty);
  let footer: ReactNode;
  if (list.isFetchingNextPage) footer = C.loadingMore;
  else if (list.isError) footer = <>
    {!!options.length && T.failed}
    {typeof requestId === "string" && /^[\w-]{1,80}$/.test(requestId) && <>{T.requestId} <CopyText value={requestId} /></>}
    <LinkButton onClick={retry}>{expired ? T.restart : msg.common.retry}</LinkButton>
  </>;
  else if (list.hasNextPage) footer = <LinkButton onClick={more}>{C.more}</LinkButton>;
  else if (options.length) footer = C.end(options.length);
  else if (q) footer = <LinkButton onClick={clearSearch}>{T.clearSearch}</LinkButton>;
  else footer = perms.has("ops.account:write") ? <Link to={envHref(env, "ops/accounts")}>{T.manage}</Link> : T.contact;

  return (
    <>
      <Select
        aria-label={msg.ops.commands.account}
        disabled={!allowed || busy}
        placeholder={T.placeholder}
        allowClear
        status={invalid ? "error" : undefined}
        value={value?.id}
        labelRender={() => value && label(value)}
        onClear={() => onChange()}
        onSelect={id => {
          const item = byId.get(id);
          if (item && !item.disabled) onChange({ id: item.id, name: item.name });
        }}
        showSearch={{ searchValue: search, onSearch: setSearch, filterOption: false }}
        onOpenChange={visible => { setOpen(visible); if (!visible) clearSearch(); }}
        options={options}
        loading={open && (loading || list.isFetching)}
        menuItemSelectedIcon={<Check size={16} aria-hidden />}
        notFoundContent={<span role="status">{empty}</span>}
        optionRender={({ data }) => (
          <HStack nowrap>
            <span className={s.accountName} title={data.label}>{match(data.label, q)}</span>
            {data.note && <span className={s.accountNote} title={data.note}>{match(data.note, q)}</span>}
          </HStack>
        )}
        onPopupScroll={event => {
          const el = event.currentTarget;
          if (!list.isError && el.scrollTop + el.clientHeight >= el.scrollHeight - 1) more();
        }}
        onInputKeyDown={event => {
          if (!enabled || denied || list.isFetching) return;
          if (event.key === "PageDown" && list.hasNextPage && !list.isError) {
            event.preventDefault();
            more();
          } else if (event.key === "Enter" && list.isError && !options.length) {
            event.preventDefault();
            retry();
          }
        }}
        popupRender={menu => <>
          {menu}
          {!denied && !loading && <div role="status" className={s.accountFooter} onMouseDown={e => e.preventDefault()}>{footer}</div>}
        </>}
      />
      {(!allowed || invalid) && <HStack>
        <span role="alert" className={s.accountError}>{!allowed ? T.denied : invalid}</span>
        {value && !required && <LinkButton disabled={busy} onClick={() => onChange()}>{T.restore}</LinkButton>}
      </HStack>}
    </>
  );
}

export function useAccountJob(env: string, options: {
  bound?: string; dirty: boolean; success: string;
  send: (username?: string, confirmEnvironment?: string) => Promise<KernelRun>;
}) {
  const navigate = useNavigate();
  const confirm = useConfirm();
  const [choice, setChoice] = useState<Choice>();
  const [invalid, setInvalid] = useState<string>();
  const bound = options.bound?.trim();
  const username = bound || choice?.id;
  const active = useRef<AbortController | null>(null);
  const lock = useRef(false);
  const choose = (item?: Choice) => { setChoice(item); setInvalid(undefined); };
  useLayoutEffect(() => {
    const current = new AbortController();
    active.current = current;
    return () => current.abort();
  }, [env, bound, choice]);
  useEffect(() => {
    if (bound) choose();
  }, [bound]);

  const submit = useAction(async (confirmEnvironment?: string) => {
    const signal = active.current?.signal;
    if (!signal || signal.aborted) throw new Error(T.changed);
    if (!bound && choice) {
      try {
        await verifyAccount(env, choice.id, signal);
      } catch (err) {
        if (signal.aborted) throw new Error(T.changed);
        const problem = accessError(err) || (isApiError(err) && err.status === 422 ? T.invalid : undefined);
        if (problem) setInvalid(problem);
        throw new Error(problem || T.failed);
      }
    }
    if (signal.aborted) throw new Error(T.changed);
    return options.send(username, confirmEnvironment);
  }, { success: options.success });

  useUnsavedGuard((options.dirty || !!choice) && !submit.isSuccess);
  useEffect(() => {
    if (submit.data) navigate(envHref(env, `ops/runs/${enc(submit.data.id)}`));
  }, [env, navigate, submit.data]);
  const start = async (confirmation?: ConfirmOptions, environment?: string) => {
    if (lock.current || (!bound && invalid)) return;
    const signal = active.current?.signal;
    lock.current = true;
    try {
      if (confirmation && !await confirm(confirmation)) return;
      if (!signal || signal.aborted) return;
      await submit.mutateAsync(environment).catch(err => {
        if (signal.aborted || !isApiError(err)) return;
        const field = err.fieldErrors.find(f => f.field === "executeUser");
        if (field && choice && !bound) setInvalid(field.message || T.invalid);
      });
    } finally {
      lock.current = false;
    }
  };
  const field = bound ? (
    <VStack gap={4}>
      <Input aria-label={msg.ops.commands.account} value={bound} readOnly />
      <span className={s.muted}>{T.bound}</span>
    </VStack>
  ) : (
    <AccountSelect env={env} value={choice} onChange={choose} invalid={invalid} onInvalid={setInvalid} busy={submit.isPending} />
  );
  return { field, username, start, busy: submit.isPending, blocked: !bound && !!invalid };
}
