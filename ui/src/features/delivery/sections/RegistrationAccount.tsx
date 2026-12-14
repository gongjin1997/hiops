import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Form, Radio, Select } from "antd";
import type { AccountCandidateItem, ImportScriptRegistration } from "@/api/schema";
import { LinkButton } from "@/components/IconButton/IconButton";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { msg } from "@/i18n";
import { candidates as C } from "@/i18n/zh-CN/features/candidates";
import { useCurrentEnvironment } from "@/lib/env";
import { errorText } from "@/lib/query/action";
import { ApiError, isApiError } from "@/lib/request/errors";
import { readRegistrationAccounts } from "../api";
import R from "../registrationMessages.json";

const T = msg.ops.accountChoice;
const valid = (id: string) => typeof id === "string" && /^[a-zA-Z0-9._-]{1,32}$/.test(id);
const available = (item: AccountCandidateItem) => item.disabled === false && valid(item.id);
const accessError = (e: unknown) => isApiError(e) && e.status === 403 ? T.denied : isApiError(e) && e.status === 404 ? T.missing : undefined;
type Field = "scriptRegistration" | "executeUser";

export function registrationError(error: unknown, field: Field) {
  if (!error || (isApiError(error) && error.fieldErrors.some(f => f.field === field))) return;
  return errorText(error);
}

// 用户名是候选的 id。别名、描述也会命中搜索，写入前必须按本环境的完整 id 重新核对。
export function useRegistrationCheck(env: string, field: Field) {
  const current = useRef<AbortController | null>(null);
  useLayoutEffect(() => {
    const request = new AbortController();
    current.current = request;
    return () => request.abort();
  }, [env, field]);
  return async (choice?: ImportScriptRegistration) => {
    const invalid = (message: string) => new ApiError(422, message, "VALIDATION_FAILED", { field });
    const signal = current.current?.signal;
    if (!signal || signal.aborted) throw invalid(C.closed);
    if (choice === undefined) return;
    if (choice.environmentId !== env || !valid(choice.executeUser)) throw invalid(R.required);
    const seen = new Set<string>();
    let cursor = "";
    do {
      seen.add(cursor);
      const page = await readRegistrationAccounts(env, choice.executeUser, cursor, signal).catch(error => {
        throw invalid(signal.aborted ? C.closed : accessError(error) || T.failed);
      });
      if (signal.aborted) throw invalid(C.closed);
      const exact = page.items.find(item => item.id === choice.executeUser);
      if (exact && available(exact)) return { environmentId: env, executeUser: exact.id };
      if (exact) break;
      cursor = page.nextCursor || "";
    } while (cursor && !seen.has(cursor));
    throw invalid(T.invalid);
  };
}

function AccountSelect({ env, value, onChange }: { env: string; value: string; onChange: (id: string) => void }) {
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setQ(search.trim()), 200);
    return () => clearTimeout(timer);
  }, [search]);

  const enabled = open && q === search.trim();
  const list = useInfiniteQuery({
    queryKey: [env, "delivery", "registration-accounts", enabled ? q : null],
    enabled, retry: false, gcTime: 0, initialPageParam: "",
    queryFn: ({ pageParam, signal }) => readRegistrationAccounts(env, q, pageParam, signal),
    getNextPageParam: (page, _pages, _cursor, used) =>
      page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined,
  });
  const loading = !enabled || list.isPending || list.isRefetching;
  const byId = new Map<string, AccountCandidateItem>();
  if (!loading && !list.error) {
    for (const page of list.data.pages) for (const item of page.items) if (item.id) byId.set(item.id, item);
  }
  const more = () => {
    if (list.hasNextPage && !list.isFetching) void list.fetchNextPage({ cancelRefetch: false });
  };
  const denied = accessError(list.error);
  const empty = denied || (loading ? msg.common.loading : list.error ? T.failed : q ? T.noMatch : T.empty);

  return (
    <Select
      aria-label={R.account}
      placeholder={T.placeholder}
      value={value || undefined}
      allowClear
      defaultActiveFirstOption={false}
      onClear={() => onChange("")}
      onSelect={id => {
        const item = byId.get(id);
        if (item && available(item)) onChange(id);
      }}
      showSearch={{ searchValue: search, onSearch: setSearch, filterOption: false }}
      onOpenChange={visible => {
        setOpen(visible);
        if (!visible) { setSearch(""); setQ(""); }
      }}
      options={Array.from(byId.values(), item => ({
        label: item.name && item.name !== item.id ? `${item.name} (${item.id})` : item.id,
        value: item.id, disabled: !available(item),
        reason: item.disabled ? item.disabledReason || C.unavailable : valid(item.id) ? "" : R.invalid,
      }))}
      optionRender={({ data }) => <HStack>{data.label}{data.reason && <Sub>{data.reason}</Sub>}</HStack>}
      loading={open && (loading || list.isFetching)}
      notFoundContent={<span role="status">{empty}</span>}
      onPopupScroll={event => {
        const el = event.currentTarget;
        if (!list.error && el.scrollTop + el.clientHeight >= el.scrollHeight - 1) more();
      }}
      onInputKeyDown={event => {
        if (event.key === "PageDown" && list.hasNextPage && !list.error) { event.preventDefault(); more(); }
      }}
      popupRender={menu => <>
        {menu}
        {!loading && !denied && <div onMouseDown={e => e.preventDefault()}>
          {list.error ? <LinkButton onClick={() => void list.refetch()}>{msg.common.retry}</LinkButton>
            : list.isFetchingNextPage ? C.loadingMore : list.hasNextPage ? <LinkButton onClick={more}>{C.more}</LinkButton>
            : byId.size ? <Sub>{C.end(byId.size)}</Sub> : !q && <Sub>{T.contact}</Sub>}
        </div>}
      </>}
    />
  );
}

// 选择指定模式后清空下拉仍须补选。只有明确切回默认模式，才能恢复自动登记范围。
function Choice({ env, importing, value, onChange }: {
  env: string; importing: boolean; value?: ImportScriptRegistration; onChange?: (choice?: ImportScriptRegistration) => void;
}) {
  const current = useCurrentEnvironment().env;
  const choose = (executeUser: string) => onChange?.({ environmentId: env, executeUser });
  return (
    <VStack gap={8}>
      <Radio.Group aria-label={R.account} value={value !== undefined} onChange={e => e.target.value ? choose("") : onChange?.(undefined)}
        options={[{ label: importing ? R.defaultImport : R.defaultRegister, value: false }, { label: R.choose, value: true }]} />
      {value ? <>
        <Sub>{R.target} · {current?.id === env ? current.name : env}</Sub>
        <AccountSelect env={env} value={value.executeUser} onChange={choose} />
        <Sub>{importing && R.shared}{R.explicitHelp}</Sub>
      </> : <Sub>{importing ? R.importDefaultHelp : R.registerDefaultHelp}</Sub>}
    </VStack>
  );
}

export function RegistrationAccount({ env, field }: { env: string; field: Field }) {
  const form = Form.useFormInstance();
  return (
    <Form.Item name={field} label={R.account} validateTrigger={[]}
      rules={[{ validator: (_, v?: ImportScriptRegistration) =>
        v === undefined || (v.environmentId === env && valid(v.executeUser)) ? Promise.resolve() : Promise.reject(new Error(R.required)) }]}>
      <Choice env={env} importing={field === "scriptRegistration"}
        onChange={() => { if (form.getFieldError(field).length) form.setFields([{ name: field, errors: [] }]); }} />
    </Form.Item>
  );
}
