import { useEffect, useState, type ReactNode } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Form, Select } from "antd";
import { Check } from "lucide-react";
import { LinkButton } from "@/components/IconButton/IconButton";
import { HStack } from "@/components/Layout/Layout";
import { msg } from "@/i18n";
import { candidates as T } from "@/i18n/zh-CN/features/candidates";
import { usePermissions } from "@/lib/auth";
import { accessError, readCandidates, type CandidateField, type Selection } from "./api";
import s from "./candidate.module.css";

function highlight(label: string, q: string) {
  const index = q ? label.toLowerCase().indexOf(q.toLowerCase()) : -1;
  if (index < 0) return label;
  return <>{label.slice(0, index)}<strong>{label.slice(index, index + q.length)}</strong>{label.slice(index + q.length)}</>;
}

type Props = { env: string; field: CandidateField };

export function EnvironmentCandidate({ env, field }: Props) {
  const perms = usePermissions(env);
  const forbidden = !perms.loading && !perms.has("env.settings:read");
  const label = T[field];
  return (
    <Form.Item
      name={field}
      label={label}
      extra={forbidden ? T.forbidden : undefined}
      rules={[{ required: true, message: forbidden ? T.forbidden : T.choose(label) }]}
    >
      <CandidateSelect key={env} env={env} field={field} disabled={perms.loading || forbidden || undefined} />
    </Form.Item>
  );
}

function CandidateSelect({ env, field, value, onChange, ...control }: Props & {
  value?: Selection;
  onChange?: (next?: Selection) => void;
  disabled?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  const term = search.trim();
  useEffect(() => {
    const timer = setTimeout(() => setQ(term), 200);
    return () => clearTimeout(timer);
  }, [term]);

  // 输入一变化就丢弃旧列表，防抖期间不允许选到旧结果。每次打开从第一页读取。
  const enabled = open && !control.disabled && term === q;
  const list = useInfiniteQuery({
    queryKey: [env, "candidates", field, enabled ? q : null],
    enabled,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => readCandidates(env, field, q, pageParam, signal),
    getNextPageParam: (page, _pages, _last, cursors) =>
      page.nextCursor && !cursors.includes(page.nextCursor) ? page.nextCursor : undefined,
    gcTime: 0,
    retry: false,
  });
  const denied = accessError(list.error);
  const pending = !enabled || list.isPending;
  const items = denied ? [] : list.data?.pages.flatMap(page => page.items) ?? [];
  const byId = new Map(items.map(item => [item.id, item]));
  const options = [...byId.values()].map(item => ({
    label: item.name,
    value: item.id,
    disabled: item.disabled,
    note: item.disabled ? item.disabledReason || T.unavailable : item.description,
  }));
  const next = () => {
    if (list.hasNextPage && !list.isFetching) void list.fetchNextPage({ cancelRefetch: false });
  };
  const retry = () => {
    if (list.isFetchNextPageError) next();
    else void list.refetch({ cancelRefetch: false });
  };
  const loading = pending || list.isRefetching;
  const empty = denied || (loading ? msg.common.loading : list.isError ? T.failed : q ? msg.common.noMatch : msg.common.noOptions);
  let footer: ReactNode;
  if (list.isFetchingNextPage) footer = T.loadingMore;
  else if (list.isError) footer = (
    <>
      {list.isFetchNextPageError && T.failed}
      <LinkButton onClick={retry}>{msg.common.retry}</LinkButton>
    </>
  );
  else if (list.hasNextPage) footer = <LinkButton onClick={next}>{T.more}</LinkButton>;
  else if (options.length) footer = T.end(options.length);

  return (
    <Select
      {...control}
      styles={{ root: { maxWidth: 480 } }}
      value={value?.env === env ? value.id : undefined}
      labelRender={() => value?.name}
      allowClear
      placeholder={T.placeholder(T[field])}
      showSearch={{ searchValue: search, onSearch: setSearch, filterOption: false }}
      onOpenChange={visible => {
        setOpen(visible);
        if (!visible) {
          setSearch("");
          setQ("");
        }
      }}
      onClear={() => onChange?.(undefined)}
      onSelect={id => {
        const item = byId.get(id);
        if (item && !item.disabled) onChange?.({ env, id: item.id, name: item.name });
      }}
      options={options}
      optionRender={({ data }) => (
        <HStack nowrap justify="between">
          <span className={s.name} title={data.label}>{highlight(data.label, q)}</span>
          {data.note && <span className={s.note} title={data.note}>{data.note}</span>}
        </HStack>
      )}
      menuItemSelectedIcon={<Check size={16} aria-hidden />}
      loading={open && (pending || list.isFetching)}
      notFoundContent={<span role="status">{empty}</span>}
      onInputKeyDown={event => {
        if (!open || denied || list.isFetching) return;
        if (event.key === "PageDown" && list.hasNextPage) {
          event.preventDefault();
          next();
        } else if (event.key === "Enter" && list.isError && !options.length) {
          event.preventDefault();
          retry();
        }
      }}
      onPopupScroll={event => {
        const el = event.currentTarget;
        if (!list.isError && el.scrollTop + el.clientHeight >= el.scrollHeight - 1) next();
      }}
      popupRender={menu => (
        <>
          {menu}
          {!denied && !loading && footer && (
            <div className={s.footer} role="status" onMouseDown={event => event.preventDefault()}>{footer}</div>
          )}
        </>
      )}
    />
  );
}
