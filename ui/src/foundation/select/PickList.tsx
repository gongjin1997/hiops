// 列表点选（DESIGN.md 5.3）：在表单里直接列出一批文件或对象，逐项点“选择”（一次一项）。
// 每项要看名称以外的信息（编号、大小、校验值、不可选原因）才能决定时用它；只看名称就够的用远程下拉。
// 列表自带高度上限，超出在列表里滚动；读取中、失败（可重试）、为空都写在列表里；还有下一页时底部“加载更多”。
import type { ReactNode } from "react";
import { Button, Typography } from "antd";
import { msg } from "@/i18n";
import { Notice } from "../feedback/Notice";
import s from "./select.module.css";

export interface PickItem {
  key: string;
  title: ReactNode;
  /** 名称下面的说明，每项一行（编号、大小、校验值、不可选原因） */
  meta?: ReactNode[];
  disabled?: boolean;
}

export interface PickListProps {
  /** 列表的名称，读屏用 */
  label: string;
  items: PickItem[];
  /** 已选项的 key：按钮变成主按钮“已选择” */
  selected?: string;
  /** 正在核对的项：按钮转圈 */
  pending?: string;
  onPick: (key: string) => void;
  /** 第一页还在读 */
  loading?: boolean;
  /** 读取失败的说明；能重试时给 onRetry */
  error?: ReactNode;
  onRetry?: () => void;
  /** 读完了且一项都没有时的说明（区分“没有”和“没搜到”由页面决定） */
  empty?: ReactNode;
  /** 还有下一页时给：底部出现“加载更多” */
  onMore?: () => void;
  loadingMore?: boolean;
  /** 列表正在刷新：暂不允许点选，防止选中马上被替换的旧项 */
  busy?: boolean;
}

export function PickList({ label, items, selected, pending, onPick, loading, error, onRetry, empty, onMore, loadingMore, busy }: PickListProps) {
  const S = msg.common.select;
  let body: ReactNode;
  if (loading) body = <Typography.Text type="secondary" role="status">{msg.common.loading}</Typography.Text>;
  else if (error) body = (
    <Notice type="error" action={onRetry && <Button size="small" onClick={onRetry}>{msg.common.retry}</Button>}>{error}</Notice>
  );
  else if (!items.length && !onMore) body = <Typography.Text type="secondary">{empty ?? msg.common.noOptions}</Typography.Text>;
  else body = items.map((item) => {
    const active = item.key === selected;
    return (
      <div role="listitem" key={item.key} className={s.pickItem}>
        <div className={s.pickBody}>
          <span>{item.title}</span>
          {item.meta?.map((line, i) => (
            <Typography.Text type="secondary" key={i} className={s.pickMeta}>{line}</Typography.Text>
          ))}
        </div>
        <Button size="small" type={active ? "primary" : "default"} aria-pressed={active}
          disabled={busy || item.disabled} loading={pending === item.key} onClick={() => onPick(item.key)}>
          {active ? S.chosen : S.pick}
        </Button>
      </div>
    );
  });
  return (
    <div role="list" aria-label={label} aria-busy={loading || loadingMore || undefined} className={s.pickList}>
      {body}
      {!loading && !error && onMore && <Button loading={loadingMore} onClick={onMore}>{S.more}</Button>}
    </div>
  );
}
