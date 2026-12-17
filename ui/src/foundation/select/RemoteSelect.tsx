// 远程下拉（DESIGN.md 5.5）：从服务端分页搜索的对象里选一个或几个。
// 候选接口统一是 ?q=&limit=&cursor= → { items: [{ id, name, description, disabled, disabledReason }], nextCursor }。
// 输入即搜（200ms 防抖），滚到底自动读下一页；下拉底部一行写状态：正在加载、读取失败可重试、已显示全部 N 项。
// 不可选的候选照常列出，第二行写原因。选项不多（几十个以内、一次读完）的用组件库 Select，不用这个。
import { useEffect, useRef, useState, type ReactNode, type UIEvent } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Button, Flex, Select, Typography } from "antd";
import { Check } from "lucide-react";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import s from "./select.module.css";

export interface CandidateLike {
  id: string;
  name: string;
  description?: string;
  disabled?: boolean;
  disabledReason?: string;
}

export interface CandidatePage<C> {
  items: C[];
  nextCursor?: string;
}

interface BaseProps<C extends CandidateLike> {
  /** 查询键前缀（环境、对象类型）；搜索词由组件补上 */
  queryKey: readonly unknown[];
  /** 读一页候选 */
  fetchPage: (q: string, cursor: string, signal: AbortSignal) => Promise<CandidatePage<C>>;
  /** 候选的显示名：默认是名称；名称和 id 不同且需要区分时写“名称 (id)” */
  itemLabel?: (item: C) => string;
  /** 在接口之外再加的限制：返回不可选的原因 */
  itemDisabled?: (item: C) => string | undefined;
  /** 已选值的显示名（编辑时的初始值，候选还没读到） */
  labels?: Record<string, string>;
  placeholder?: string;
  disabled?: boolean;
  status?: "error" | "warning";
  allowClear?: boolean;
  /** 没有任何候选时，下拉里的提示（如去哪里登记） */
  emptyHint?: ReactNode;
  id?: string;
  "aria-label"?: string;
  /** 默认占满所在的表单列 */
  width?: number | "100%";
}

export interface RemoteSelectSingleProps<C extends CandidateLike> extends BaseProps<C> {
  multiple?: false;
  value?: string;
  onChange?: (value: string | undefined, item?: C) => void;
}

export interface RemoteSelectMultipleProps<C extends CandidateLike> extends BaseProps<C> {
  multiple: true;
  value?: string[];
  onChange?: (value: string[], items: C[]) => void;
}

export type RemoteSelectProps<C extends CandidateLike> = RemoteSelectSingleProps<C> | RemoteSelectMultipleProps<C>;

/** 把搜索词在文字里加粗。 */
function highlight(text: string, q: string): ReactNode {
  const at = q ? text.toLowerCase().indexOf(q.toLowerCase()) : -1;
  if (at < 0) return text;
  return (
    <>
      {text.slice(0, at)}
      <strong>{text.slice(at, at + q.length)}</strong>
      {text.slice(at + q.length)}
    </>
  );
}

function errorText(error: unknown): string {
  if (isApiError(error) && error.status === 403) return msg.common.select.forbidden;
  return msg.common.select.failed;
}

export function RemoteSelect<C extends CandidateLike>(props: RemoteSelectProps<C>) {
  const { queryKey, fetchPage, itemLabel = (c: C) => c.name || c.id, itemDisabled, labels, placeholder, disabled, status, allowClear = true, emptyHint,
    id, width = "100%" } = props;
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  const term = search.trim();
  useEffect(() => {
    const t = window.setTimeout(() => setQ(term), 200);
    return () => window.clearTimeout(t);
  }, [term]);
  // 读到过的候选：已选值的显示名、onChange 回传的对象都从这里取
  const seen = useRef(new Map<string, C>());

  const enabled = open && q === term;
  const list = useInfiniteQuery({
    queryKey: [...queryKey, "candidates", q],
    enabled,
    retry: false,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => fetchPage(q, pageParam, signal),
    getNextPageParam: (page, _pages, _cursor, used) => (page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined),
  });

  const items = new Map<string, C>();
  for (const page of list.data?.pages ?? []) {
    for (const item of page.items) {
      if (!item.id) continue;
      const reason = itemDisabled?.(item);
      const merged = reason ? { ...item, disabled: true, disabledReason: reason } : item;
      items.set(item.id, merged);
      seen.current.set(item.id, merged);
    }
  }
  const options = Array.from(items.values(), (item) => ({
    value: item.id,
    label: itemLabel(item),
    disabled: !!item.disabled,
    note: item.disabled ? item.disabledReason || msg.common.select.unavailable : item.description,
  }));

  const more = () => {
    if (list.hasNextPage && !list.isFetching) void list.fetchNextPage({ cancelRefetch: false });
  };
  const loading = enabled && list.isPending;
  const failed = list.isError;

  let footer: ReactNode = null;
  if (list.isFetchingNextPage) footer = msg.common.select.loadingMore;
  else if (failed && options.length > 0) footer = (
    <>
      {errorText(list.error)}
      <Button type="link" size="small" onClick={() => (list.isFetchNextPageError ? more() : void list.refetch())}>{msg.common.retry}</Button>
    </>
  );
  else if (!list.hasNextPage && options.length > 0) footer = msg.common.select.allShown(options.length);

  let empty: ReactNode;
  if (!enabled || loading) empty = msg.common.loading;
  else if (failed) empty = (
    <>
      {errorText(list.error)}
      <Button type="link" size="small" onClick={() => void list.refetch()}>{msg.common.retry}</Button>
    </>
  );
  else if (q) empty = msg.common.noMatch;
  else empty = emptyHint ?? msg.common.noOptions;

  const labelOf = (value: string) => {
    const item = seen.current.get(value);
    return item ? itemLabel(item) : labels?.[value] ?? value;
  };
  const clearSearch = () => {
    setSearch("");
    setQ("");
  };

  const common = {
    id,
    "aria-label": props["aria-label"],
    style: { width },
    placeholder: placeholder ?? msg.common.choose,
    disabled,
    status,
    allowClear,
    options,
    loading: open && list.isFetching,
    showSearch: { searchValue: search, onSearch: setSearch, filterOption: false as const },
    onOpenChange: (visible: boolean) => {
      setOpen(visible);
      if (!visible) clearSearch();
    },
    labelRender: ({ value }: { value: string | number }) => labelOf(String(value)),
    menuItemSelectedIcon: <Check size={16} aria-hidden />,
    notFoundContent: <span role="status">{empty}</span>,
    optionRender: ({ data }: { data: { label?: ReactNode; note?: unknown } }) => (
      <Flex vertical className={s.option}>
        <span className={s.optionName}>{highlight(String(data.label ?? ""), q)}</span>
        {typeof data.note === "string" && data.note && <Typography.Text type="secondary" className={s.optionNote}>{highlight(data.note, q)}</Typography.Text>}
      </Flex>
    ),
    onPopupScroll: (e: UIEvent<HTMLDivElement>) => {
      const el = e.currentTarget;
      if (!failed && el.scrollTop + el.clientHeight >= el.scrollHeight - 1) more();
    },
    popupRender: (menu: ReactNode) => (
      <>
        {menu}
        {footer && (
          <div role="status" className={s.status} onMouseDown={(e) => e.preventDefault()}>
            {footer}
          </div>
        )}
      </>
    ),
  };

  if (props.multiple) {
    const { value, onChange } = props;
    return (
      <Select<string[]>
        {...common}
        mode="multiple"
        value={value}
        onChange={(next) => onChange?.(next, next.map((v) => seen.current.get(v)).filter((c): c is C => !!c))}
      />
    );
  }
  const { value, onChange } = props;
  return (
    <Select<string>
      {...common}
      value={value}
      onChange={(next) => onChange?.(next ?? undefined, next ? seen.current.get(next) : undefined)}
    />
  );
}
