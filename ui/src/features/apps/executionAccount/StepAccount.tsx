import { useEffect, useState } from "react";
import { skipToken, useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Select } from "antd";
import type { AccountCandidateItem, AccountCandidateListResponse } from "@/api/schema";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Sub, VStack } from "@/components/Layout/Layout";
import { msg } from "@/i18n";
import { authKeys, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { envApi, envKeys, type Environment } from "@/lib/env";
import { api, itemsOf } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { appsKeys, type RegisteredScriptOption } from "../api";
import { isApproved } from "../stepInputs";
import M from "../stepMessages.json";
import L from "./messages.json";

const T = msg.ops.accountChoice;
const label = msg.apps.editor.steps.fields.execUser;
type Scripts = { items: RegisteredScriptOption[] };
type Props = { env: string; value: string; scriptId?: string; locked?: boolean; invalid?: boolean; choose: (id: string) => void };
const actor = (me?: Me) => [me?.user?.subjectType, me?.user?.id];
function scope(env: string, nav?: Navigation, envs?: Environment[], me?: Me) {
  const current = envs?.find(e => e.id === env);
  if (!current || nav?.environmentId !== env || !nav.permissions.includes("deploy.template:write") ||
    !nav.permissions.includes("ops.record:read")) return;
  return JSON.stringify([env, current.appId, ...actor(me)]);
}
function binding(id?: string, scripts?: Scripts) {
  if (!id) return "";
  const script = itemsOf(scripts).find(s => s.id === id);
  if (script && isApproved(script)) return script.executeUser || "";
}

export function StepAccount(props: Props) {
  const { env, value, locked, scriptId } = props;
  const nav = useNavigation(env);
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken });
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken });
  const scripts = useQuery<Scripts>({ queryKey: appsKeys.scripts(env), queryFn: skipToken });
  const key = !nav.error && !me.error && !envs.error && scope(env, nav.data, envs.data, me.data);
  const account = scriptId && scripts.error ? undefined : binding(scriptId, scripts.data);
  if (locked || !key || account === undefined || (account && value === account)) {
    return <VStack gap={4}>
      <Select aria-label={label} disabled value={value || undefined} placeholder={T.placeholder} />
      {!locked && <Sub>{!key ? T.denied : account === undefined ? L.unverified : T.bound}</Sub>}
    </VStack>;
  }
  return <AccountChoice {...props} key={JSON.stringify([key, scriptId, account])} access={key} account={account} />;
}

// 与部署步骤保存校验 IACFileUserRegex 一致。候选 id 已经是用户名。
const valid = (id: string) => /^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$/.test(id);

function AccountChoice({ env, value, scriptId, access, account, invalid, choose }: Props & { access: string; account: string }) {
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  const term = search.trim();
  useEffect(() => {
    const timer = setTimeout(() => setQ(term), 200);
    return () => clearTimeout(timer);
  }, [term]);
  const enabled = open && term === q;
  const query = useInfiniteQuery({
    queryKey: [env, "apps", "step-account", access, enabled ? q : null], enabled,
    initialPageParam: "", gcTime: 0, retry: false, refetchOnWindowFocus: false,
    queryFn: async ({ signal, pageParam }) => {
      const data = await api.get<AccountCandidateListResponse>(envApi(env, "/ops/accounts/candidates"), {
        signal, query: { q, limit: 20, cursor: pageParam },
      });
      if (!Array.isArray(data?.items) || (data.nextCursor != null && typeof data.nextCursor !== "string")) throw new Error(T.failed);
      return {
        items: data.items.filter(item => typeof item?.id === "string" && item.id.trim())
          .map(({ id, name, disabled }) => ({ id, name: typeof name === "string" ? name : "", disabled: disabled !== false })),
        nextCursor: data.nextCursor,
      };
    },
    getNextPageParam: (page, _, _cursor, used) => page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined,
  });
  const status = isApiError(query.error) ? query.error.status : undefined;
  const denied = status === 403 ? T.denied : status === 404 ? T.missing : undefined;
  const expired = query.isFetchNextPageError && status === 400;
  const loading = !enabled || query.isPending || query.isRefetching;
  const items = new Map<string, AccountCandidateItem>();
  if (!loading && !query.error) {
    for (const page of query.data.pages) for (const item of page.items) items.set(item.id, item);
  }
  const available = (item: AccountCandidateItem) => !item.disabled && valid(item.id) && (!account || item.id === account);
  const more = () => {
    if (query.hasNextPage && !query.isFetching && !query.error) void query.fetchNextPage({ cancelRefetch: false });
  };
  function select(id: string) {
    const item = items.get(id);
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    const envs = client.getQueryState<Environment[]>(envKeys.list);
    const me = client.getQueryState<Me>(authKeys.me);
    const scripts = client.getQueryState<Scripts>(appsKeys.scripts(env));
    if (!item || !available(item) || nav?.error || envs?.error || me?.error || (scriptId && scripts?.error) ||
      scope(env, nav?.data, envs?.data, me?.data) !== access || binding(scriptId, scripts?.data) !== account) return;
    choose(item.id);
  }
  return <VStack gap={4}>
    <Select aria-label={label} placeholder={T.placeholder} value={value || undefined} onSelect={select}
      defaultActiveFirstOption={false} status={invalid || account ? "error" : undefined}
      showSearch={{ searchValue: search, onSearch: setSearch, filterOption: false }}
      onOpenChange={visible => { setOpen(visible); if (!visible) { setQ(""); setSearch(""); } }}
      loading={open && (loading || query.isFetching)}
      notFoundContent={<span role="status">{denied || (loading ? msg.common.loading :
        expired ? T.expired : query.error ? T.failed : q ? T.noMatch : T.empty)}</span>}
      options={[...items.values()].map(item => ({
        value: item.id, disabled: !available(item),
        label: item.name && item.name !== item.id ? item.name + " (" + item.id + ")" : item.id,
      }))}
      onPopupScroll={event => {
        const el = event.currentTarget;
        if (el.scrollTop + el.clientHeight >= el.scrollHeight - 1) more();
      }}
      popupRender={menu => <>
        {menu}
        <div onMouseDown={e => e.preventDefault()}>
          {query.error && !denied ? <LinkButton onClick={() => void query.refetch()}>{expired ? T.restart : msg.common.retry}</LinkButton> :
            !query.error && query.hasNextPage && <LinkButton disabled={query.isFetching} onClick={more}>{M.more}</LinkButton>}
        </div>
      </>} />
    {account && <Sub>{L.mismatch} {account}</Sub>}
    {items.has(value) && !available(items.get(value)!) && <Sub>{L.invalid}</Sub>}
  </VStack>;
}
