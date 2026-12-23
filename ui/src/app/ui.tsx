// 全站共用的小零件。能直接用 Ant Design 的就直接用，这里只放反复出现的组合。
import { useState, type ReactNode } from "react";
import { App, Badge, Button, Input, Spin, Tooltip } from "antd";
import { Check, Copy, Eye, EyeOff, Search } from "lucide-react";
import { api, errorText } from "@/lib/api";
import { copyText } from "@/lib/compat/clipboard";
import type { Action, InstallStatus, RunStatus, TaskStatus } from "@/lib/types";
import s from "./ui.module.css";

const cx = (...names: (string | false | undefined)[]) => names.filter(Boolean).join(" ");

/** 白色面板。fill 时占满剩下的高度，体自己滚动；flush 时体不留边，给表格用。 */
export function Panel({ title, extra, foot, fill, flush, children, className }: {
  title?: ReactNode; extra?: ReactNode; foot?: ReactNode; fill?: boolean; flush?: boolean; children: ReactNode; className?: string;
}) {
  return (
    <section className={cx(s.panel, fill && s.fill, className)}>
      {(title || extra) && (
        <header className={s.head}>
          {title && <h2 className={s.title}>{title}</h2>}
          {extra && <div className={s.extra}>{extra}</div>}
        </header>
      )}
      <div className={cx(s.body, flush && s.flush)}>{children}</div>
      {foot && <footer className={s.foot}>{foot}</footer>}
    </section>
  );
}

/** 没有内容、读取失败时居中的说明。 */
export function State({ title, children, action }: { title: ReactNode; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className={s.state}>
      <div className={s.stateTitle}>{title}</div>
      {children && <div className={s.stateText}>{children}</div>}
      {action && <div className={s.stateAction}>{action}</div>}
    </div>
  );
}

/** 读数据时的三种样子：读取中、失败、读到了。 */
export function Loaded<T>({ query, children }: {
  query: { data?: T; error: unknown; refetch: () => unknown; isFetching: boolean }; children: (data: T) => ReactNode;
}) {
  if (query.data !== undefined) return <>{children(query.data)}</>;
  if (query.error) {
    return <State title="读取失败" action={<Button onClick={() => void query.refetch()} loading={query.isFetching}>重试</Button>}>{errorText(query.error)}</State>;
  }
  return <div className={s.state} role="status" aria-label="正在读取"><Spin /></div>;
}

/** 列表上面左边的搜索框，边输边筛。 */
export function SearchBox({ hint, onChange, autoFocus }: { hint: string; onChange: (word: string) => void; autoFocus?: boolean }) {
  return <Input className={s.search} allowClear autoFocus={autoFocus} prefix={<Search size={14} aria-hidden />} placeholder={hint} aria-label={hint} onChange={(e) => onChange(e.target.value)} />;
}

/** 表格最后一列的几个文字按钮，文字和表头对齐。 */
export const RowActions = ({ children }: { children: ReactNode }) => <span className={s.rowActions}>{children}</span>;

export function Facts({ items }: { items: [ReactNode, ReactNode][] }) {
  return <dl className={s.facts}>{items.map(([k, v], i) => <div key={i}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>;
}

export function CopyButton({ text, label = "复制" }: { text: string | (() => Promise<string>); label?: string }) {
  const { message } = App.useApp();
  const [done, setDone] = useState(false);
  const copy = async () => {
    try {
      const ok = await copyText(typeof text === "string" ? text : await text());
      if (!ok) { message.error("浏览器不让复制，请手动选中复制"); return; }
      setDone(true);
      window.setTimeout(() => setDone(false), 1500);
    } catch (e) {
      message.error(errorText(e));
    }
  };
  return (
    <Tooltip title={done ? "已复制" : label}>
      <Button type="text" size="small" aria-label={label} icon={done ? <Check size={14} aria-hidden /> : <Copy size={14} aria-hidden />} onClick={() => void copy()} />
    </Tooltip>
  );
}

/** 一段要拿去执行的命令。 */
export function Command({ children }: { children: string }) {
  return <div className={s.command}><code>{children}</code><CopyButton text={children} label="复制命令" /></div>;
}

/** 网址点开，其他的直接显示，都能复制。 */
export function Value({ text }: { text: string }) {
  return (
    <span className={s.copy}>
      {/^https?:\/\//.test(text) ? <a className="hi-link" href={text} target="_blank" rel="noreferrer">{text}</a> : <span>{text}</span>}
      <CopyButton text={text} />
    </span>
  );
}

/** 密码：平时不显示，点了才向平台要，平台会记一条操作记录。 */
export function Secret({ install, name }: { install: string; name: string }) {
  const { message } = App.useApp();
  const [value, setValue] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const get = async () => value ?? (await api.post<{ value: string }>(`/installs/${install}/secret`, { name })).value;
  const toggle = async () => {
    if (value !== null) { setValue(null); return; }
    setBusy(true);
    try { setValue(await get()); } catch (e) { message.error(errorText(e)); } finally { setBusy(false); }
  };
  const label = value === null ? "显示" : "隐藏";
  return (
    <span className={s.copy}>
      <span className={value === null ? undefined : "hi-mono"}>{value ?? "••••••••"}</span>
      <Tooltip title={label}>
        <Button type="text" size="small" aria-label={label} loading={busy} onClick={() => void toggle()}
          icon={value === null ? <Eye size={14} aria-hidden /> : <EyeOff size={14} aria-hidden />} />
      </Tooltip>
      <CopyButton text={get} />
    </span>
  );
}

type Tone = "success" | "processing" | "warning" | "error" | "default";
const badge = <K extends string>(map: Record<K, [Tone, string]>) => function Status({ value }: { value: K }) {
  return <Badge status={map[value][0]} text={map[value][1]} />;
};
export const actionText: Record<Action, string> = { install: "安装", upgrade: "升级", update: "改设置", rollback: "回退", check: "检查", uninstall: "卸载" };
/** 安装的状态。正在做、没做完时说清楚是在做什么；好不好看不出来的，不说成正常。 */
export function InstallState({ status, action }: { status: InstallStatus; action: Action }) {
  const map: Record<InstallStatus, [Tone, string, string?]> = {
    running: ["processing", `正在${actionText[action]}`], ok: ["success", "正常", "平台每 10 分钟自动检查一次"], unhealthy: ["error", "检查没过"],
    installed: ["success", "已装好", "安装包没有写检查，服务好不好平台看不出来"], offline: ["warning", "有机器离线"],
    failed: ["error", `${actionText[action]}没做完`], removed: ["default", "已卸载"], forgotten: ["default", "不再管理", "只删了平台上的记录，机器上的东西没动"],
  };
  const [tone, text, title] = map[status];
  return <Badge status={tone} text={text} title={title} />;
}
/** 装好了，没在做什么，也没出问题。 */
export const settled = (s: InstallStatus) => s === "ok" || s === "installed";
export const RunState = badge<RunStatus>({
  running: ["processing", "进行中"], stopping: ["processing", "正在停止"], success: ["success", "成功"], failed: ["error", "失败"], stopped: ["warning", "已停止"],
});
export const TaskState = badge<TaskStatus>({
  waiting: ["default", "未开始"], pending: ["default", "等机器领取"], running: ["processing", "执行中"], success: ["success", "成功"],
  failed: ["error", "失败"], canceled: ["warning", "已停止"], skipped: ["default", "已跳过"],
});

/** 执行一个操作：失败时弹出原因。返回是否成功。 */
export function useAct() {
  const { message } = App.useApp();
  return async (f: () => Promise<unknown>, done?: string): Promise<boolean> => {
    try {
      await f();
      if (done) message.success(done);
      return true;
    } catch (e) {
      message.error(errorText(e));
      return false;
    }
  };
}
