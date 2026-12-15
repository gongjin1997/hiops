import { useEffect, useState } from "react";
import { Radio, Select } from "antd";
import { useInfiniteQuery } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { Field, Sub, VStack } from "@/components/Layout/Layout";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { safeLabel, type Label as Candidate } from "../configUpdates";
import { inScope } from "../stackTemplates/requests";
import { protectedData, type Label, type Mode } from "./model";
import type { useStackSources } from "./useStackSources";
import M from "./messages.json";

type State = ReturnType<typeof useStackSources>;
type Props = { env: string; app?: string; state: State; clearError: () => void; labelError?: string };

function Labels({ env, app, state, clearError, labelError }: Props) {
  const [q, setQ] = useState("");
  const options = useInfiniteQuery({
    queryKey: [env, "apps", "stack-labels", app, q],
    initialPageParam: "", retry: false, gcTime: 0, refetchOnWindowFocus: false,
    queryFn: async ({ pageParam, signal }) => {
      const result = await api.get<{ items: Candidate[]; nextCursor?: string }>(envApi(env, "/config-center/labels/candidates"),
        { query: { q, limit: 20, cursor: pageParam }, signal });
      if (!Array.isArray(result?.items) || !inScope(result, env, app)) throw new Error(M.labelError);
      const items = result.items.filter(row => safeLabel(row) && row.id.toLowerCase() !== "global" && inScope(row, env, app) && !protectedData({ ...row }))
        .map(({ id, name }) => ({ id, name }));
      return { items, next: result.nextCursor };
    },
    getNextPageParam: (last, _pages, _previous, used) =>
      last.next && !used.includes(last.next) ? last.next : undefined,
  });
  const denied = isApiError(options.error) && [401, 403, 404].includes(options.error.status);
  const { denyLabels } = state;
  useEffect(() => {
    if (denied && state.labels.length) denyLabels();
  }, [denied, denyLabels, state.labels.length]);

  const available = new Map<string, Label>();
  for (const page of options.data?.pages ?? []) for (const item of page.items) available.set(item.id, item);
  const selected = new Map(state.labels.map(l => [l.id, l]));
  return <Field label={M.labels} required error={labelError}>
    <VStack gap={4}>
      <Select mode="multiple" maxTagCount={3} allowClear aria-label={M.search} placeholder={M.placeholder}
        showSearch={{ filterOption: false, onSearch: value => setQ(value.trim()) }}
        loading={options.isFetching} disabled={denied}
        notFoundContent={options.isFetching ? msg.common.loading : M.empty}
        value={denied ? [] : state.labels.map(l => l.id)}
        options={[...new Map([...selected, ...available]).values()].map(l => ({ value: l.id, label: l.name }))}
        onPopupScroll={e => {
          const node = e.currentTarget;
          if (node.scrollHeight - node.clientHeight - node.scrollTop < 32 && options.hasNextPage && !options.isFetching)
            void options.fetchNextPage();
        }}
        onChange={(ids: string[]) => {
          if (denied) return;
          const rows = ids.map(id => available.get(id) ?? selected.get(id));
          if (rows.every((row): row is Label => !!row)) {
            clearError();
            setQ("");
            state.changeLabels(rows);
          }
        }} />
      {options.isError ? <Notice type="error" action={<LinkButton onClick={() => void options.refetch()}>{msg.common.retry}</LinkButton>}>
        {denied ? M.denied : M.labelError}
      </Notice> : options.hasNextPage && <LinkButton onClick={() => void options.fetchNextPage()}>{M.more}</LinkButton>}
      <Sub>{state.empty ? M.pick : M.labelsHint}</Sub>
    </VStack>
  </Field>;
}

export function SourceFields(props: Props) {
  const { state, clearError } = props;
  if (!state.config && !state.global && !state.enabled) return null;
  return <VStack gap={8}>
    <Field label={M.heading}>
      <Radio.Group aria-label={M.heading} value={state.mode} onChange={e => {
        clearError();
        state.changeMode(e.target.value as Mode);
      }}>
        <Radio value="template">{M.template}</Radio>
        {state.global && <Radio value="global">{M.global}</Radio>}
        {state.config && <Radio value="labels">{M.labels}</Radio>}
      </Radio.Group>
    </Field>
    {state.mode === "global" && state.permitted && <Sub>{M.globalHint}</Sub>}
    {state.mode === "labels" && state.permitted && <Labels {...props} />}
    {state.loading && <span className="hi-hint" role="status">{M.loading}</span>}
    {state.error && <Notice type="error">{state.error}</Notice>}
  </VStack>;
}
