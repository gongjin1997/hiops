import { useEffect, useLayoutEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Input } from "antd";
import { Search } from "lucide-react";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { CopyText } from "@/components/Display/Display";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { authKeys, type Me, type Navigation } from "@/lib/auth";
import { envKeys, type Environment } from "@/lib/env";
import { opsKeys, type OpsScript } from "../api";
import type { useRegistry } from "../scriptParams/registry";
import { loadReferences, rowKey, selection, type Reference } from "./references";
import L from "./messages.json";

const C = msg.common;
const columns: Column<Reference>[] = [
  { key: "template", title: L.template, render: (_, r) => <VStack gap={4}>
    <strong>{r.templateName || C.empty}</strong><Sub>{r.templateId}</Sub>
  </VStack> },
  { key: "version", title: L.version, width: 116, priority: 1, dataIndex: "templateVersion" },
  { key: "kinds", title: L.kinds, width: 320, priority: 1, render: (_, r) => <HStack gap={4}>
    {r.kinds.map(k => <Tag key={k}>{L[k]}</Tag>)}
  </HStack> },
];

type Scope = { env: string; app: string; actor: string; subject?: string };
type Selected = NonNullable<ReturnType<typeof selection>> & { context: string };

export function useTemplateReferences(scope: Scope, enabled: boolean, registry: ReturnType<typeof useRegistry>) {
  const { env, app, actor, subject } = scope;
  const client = useQueryClient();
  const [selected, setSelected] = useState<Selected>();
  const context = JSON.stringify(scope);

  function active(script: Selected) {
    if (!enabled || script.context !== context) return false;
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    const me = client.getQueryState<Me>(authKeys.me);
    const envs = client.getQueryState<Environment[]>(envKeys.list);
    const source = client.getQueryState<OpsScript[]>([...opsKeys.scripts(env), "registry", app, actor]);
    const row = source?.data?.find(s => s.id === script.id);
    return !nav?.error && nav?.data?.environmentId === env && nav.data.permissions.includes("ops.record:read") &&
      nav.data.permissions.includes("deploy.template:read") && !me?.error && me?.data?.user?.id === actor &&
      me.data.user.subjectType === subject && !envs?.error && envs?.data?.find(e => e.id === env)?.appId === app &&
      !source?.error && !!row && selection(row, env, app)?.stamp === script.stamp;
  }

  const valid = selected && active(selected);
  useLayoutEffect(() => { if (selected && !valid) setSelected(undefined); }, [selected, valid]);
  const close = () => setSelected(undefined);
  return {
    action(row: OpsScript) {
      const script = enabled && selection(row, env, app);
      if (!script) return false;
      return { key: "references", label: L.action, onClick: () => {
        const next = { ...script, context };
        if (active(next)) setSelected(next);
      } };
    },
    drawer: selected && valid && <TemplateReferences key={selected.stamp} env={env} script={selected}
      allowed={() => active(selected)} close={close} reload={() => { close(); void registry.refetch(); }} />,
  };
}

function TemplateReferences({ env, script, allowed, close, reload }: {
  env: string; script: Selected; allowed: () => boolean; close: () => void; reload: () => void;
}) {
  const [term, setTerm] = useState("");
  const [history, setHistory] = useState<string[]>([]);
  const [q, setQ] = useState("");
  const [composing, setComposing] = useState(false);
  // 输入一变就退出原查询。等输入法选词完成，再按回车或停输提交检索。
  const pending = composing || term.trim() !== q;
  useEffect(() => {
    if (composing || !pending) return;
    const timer = window.setTimeout(() => setQ(term.trim()), 300);
    return () => window.clearTimeout(timer);
  }, [term, composing, pending]);
  const query = useQuery({
    queryKey: [env, "ops", "script-template-references", script.context, script.stamp, pending ? null : q, history.at(-1)],
    enabled: !pending,
    queryFn: ({ signal }) => loadReferences(env, script.id, q, history, signal, allowed),
    retry: false, gcTime: 0, staleTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false,
  });
  const error = query.isPaused ? L.failed : query.error?.message;
  const page = query.isSuccess && query.fetchStatus === "idle" ? query.data : undefined;
  const next = page?.nextCursor;
  function retry() {
    if (error === L.changed) reload();
    else if (error === L.cursor && history.length) setHistory([]);
    else void query.refetch();
  }

  return <FormDrawer open readOnly title={L.title} onClose={close} onSubmit={close}
    extraFooter={page && (!!history.length || next) && <HStack>
      <Button disabled={!history.length} onClick={() => setHistory(history.slice(0, -1))}>{C.prevPage}</Button>
      <Sub>{C.pageOf(history.length + 1)}</Sub>
      <Button disabled={!next} onClick={() => next && setHistory([...history, next])}>{C.nextPage}</Button>
    </HStack>}>
    <VStack gap={12}>
      <HStack justify="between"><strong>{script.name}</strong><HStack gap={4}><Sub>{L.scriptId}</Sub><CopyText value={script.id} /></HStack></HStack>
      <Notice>{L.hint}</Notice>
      <HStack nowrap>
        <Input prefix={<Search size={16} aria-hidden />} aria-label={L.search} placeholder={L.search} allowClear value={term}
          disabled={error === L.denied || error === L.changed}
          onCompositionStart={() => setComposing(true)} onCompositionEnd={() => setComposing(false)}
          onPressEnter={event => { if (!composing && !event.nativeEvent.isComposing) setQ(term.trim()); }}
          onChange={event => {
            const value = event.target.value;
            setTerm(value);
            setHistory([]);
            if (!value) setQ("");
          }} />
        {!error && <Button disabled={pending || query.isFetching} onClick={retry}>{C.refresh}</Button>}
      </HStack>
      {pending || query.isFetching ? <Sub>{C.loading}</Sub> : error ?
        <Notice type="error" action={error !== L.denied && error !== L.query &&
          <Button size="small" onClick={retry}>{error === L.changed ? L.reload : error === L.cursor ? L.restart : C.retry}</Button>}>
          <span>{error}</span>
        </Notice> :
        <DataTable<Reference> inset noFoot ariaLabel={L.title} rowKey={rowKey} columns={columns} data={page?.items}
          query={LOADED} empty={{ title: q ? L.noMatch : L.empty }} />}
    </VStack>
  </FormDrawer>;
}
