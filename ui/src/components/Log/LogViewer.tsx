// 日志（DESIGN.md 5.29）：查找、换行、跟随、复制、下载全部、全屏；错误行、警告行着色；大日志先载入最后 2,000 行。
import { Fragment, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { App, Button, Input, Switch } from "antd";
import { Copy, Download, Maximize, Minimize, Search } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "@/components/IconButton/IconButton";
import s from "./log.module.css";

export type LogLevel = "error" | "warn" | "system" | "info";
export interface LogLine {
  text: string;
  level?: LogLevel;
}

const ERR = /\b(error|fatal|failed|failure|exception|panic)\b|错误|失败|异常/i;
const WARN = /\b(warn|warning)\b|警告/i;

/** 没有标级别的行按关键字判断错误、警告。 */
export function toLogLines(text: string, system?: (line: string) => boolean): LogLine[] {
  return text.replace(/\r\n/g, "\n").split("\n").map((t) => ({
    text: t,
    level: system?.(t) ? "system" : ERR.test(t) ? "error" : WARN.test(t) ? "warn" : "info",
  }));
}

export interface LogViewerProps {
  lines: LogLine[];
  /** 执行中：默认跟随最新，到终态后停止 */
  running?: boolean;
  /** 到达终态后最后一行写明结果和退出码 */
  endNote?: ReactNode;
  hasEarlier?: boolean;
  onLoadEarlier?: () => void;
  loadingEarlier?: boolean;
  filename?: string;
  bordered?: boolean;
  /** 工具条左侧的额外内容（如主机名） */
  title?: ReactNode;
  ariaLabel: string;
}

export function LogViewer({ lines, running, endNote, hasEarlier, onLoadEarlier, loadingEarlier, filename = "log.txt", bordered, title, ariaLabel }: LogViewerProps) {
  const { message } = App.useApp();
  const [q, setQ] = useState("");
  const [wrap, setWrap] = useState(true);
  const [follow, setFollow] = useState(!!running);
  const [full, setFull] = useState(false);
  const [cursor, setCursor] = useState(0);
  const scrollRef = useRef<HTMLDivElement>(null);
  const programmatic = useRef(false);

  useEffect(() => setFollow(!!running), [running]);

  const hits = useMemo(() => {
    const kw = q.trim().toLowerCase();
    if (!kw) return [] as number[];
    const out: number[] = [];
    lines.forEach((l, i) => {
      if (l.text.toLowerCase().includes(kw)) out.push(i);
    });
    return out;
  }, [lines, q]);
  const hitSet = useMemo(() => new Set(hits), [hits]);

  // 跟随最新：有新行时滚到底部
  useEffect(() => {
    const el = scrollRef.current;
    if (!el || !follow) return;
    programmatic.current = true;
    el.scrollTop = el.scrollHeight;
  }, [lines.length, follow]);

  const onScroll = () => {
    const el = scrollRef.current;
    if (!el) return;
    if (programmatic.current) {
      programmatic.current = false;
      return;
    }
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    if (!atBottom && follow) setFollow(false);
  };

  const jump = (i: number) => {
    const target = hits[i];
    if (target === undefined) return;
    setFollow(false);
    setCursor(i);
    const el = scrollRef.current?.querySelector(`[data-ln="${target}"]`);
    if (el) (el as HTMLElement).scrollIntoView({ block: "center" });
  };

  const all = lines.map((l) => l.text).join("\n");
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(all);
      void message.success(msg.common.copied);
    } catch {
      void message.error(msg.common.errors.operationFailed(0));
    }
  };
  const download = () => {
    const url = URL.createObjectURL(new Blob([all], { type: "text/plain;charset=utf-8" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    a.click();
    URL.revokeObjectURL(url);
  };

  const kw = q.trim();
  const renderText = (t: string, isHit: boolean) => {
    if (!isHit || !kw) return t || " ";
    const parts: ReactNode[] = [];
    const lower = t.toLowerCase();
    const k = kw.toLowerCase();
    let i = 0;
    let at = lower.indexOf(k);
    while (at >= 0) {
      parts.push(t.slice(i, at), <mark key={at}>{t.slice(at, at + kw.length)}</mark>);
      i = at + kw.length;
      at = lower.indexOf(k, i);
    }
    parts.push(t.slice(i));
    return <>{parts.map((p, j) => <Fragment key={j}>{p}</Fragment>)}</>;
  };

  return (
    <div className={[s.box, bordered ? s.bordered : "", full ? s.full : ""].join(" ")}>
      <div className={s.bar}>
        {title}
        <Input
          size="small"
          style={{ width: 200 }}
          prefix={<Search size={14} aria-hidden />}
          placeholder={msg.common.logSearch}
          aria-label={msg.common.logSearch}
          allowClear
          value={q}
          onChange={(e) => { setQ(e.target.value); setCursor(0); }}
          onPressEnter={() => jump(hits.length ? (cursor + 1) % hits.length : 0)}
        />
        {kw && <span className={s.count}>{hits.length ? `${cursor + 1} / ${hits.length}` : "0 / 0"}</span>}
        <label className={s.switch}>
          <Switch size="small" checked={wrap} onChange={setWrap} />
          {msg.common.logWrap}
        </label>
        {running !== undefined && (
          <label className={s.switch}>
            <Switch size="small" checked={follow} onChange={setFollow} />
            {msg.common.logFollow}
          </label>
        )}
        <div className={s.right}>
          <IconButton size="sm" label={msg.common.copy} icon={<Copy size={14} aria-hidden />} onClick={() => void copy()} />
          <IconButton size="sm" label={msg.common.logDownload} icon={<Download size={14} aria-hidden />} onClick={download} />
          <IconButton size="sm" label={full ? msg.common.exitFullscreen : msg.common.fullscreen} icon={full ? <Minimize size={14} aria-hidden /> : <Maximize size={14} aria-hidden />} onClick={() => setFull((v) => !v)} />
        </div>
      </div>
      <div ref={scrollRef} className={[s.scroll, wrap ? s.wrapOn : ""].join(" ")} onScroll={onScroll} role="log" aria-label={ariaLabel} aria-live={running ? "polite" : "off"} tabIndex={0}>
        {hasEarlier && onLoadEarlier && (
          <div className={s.earlier}>
            <Button size="small" loading={loadingEarlier} onClick={onLoadEarlier}>{msg.common.logEarlier}</Button>
          </div>
        )}
        {lines.length === 0 && <div className={s.empty}>{running ? msg.common.loading : msg.common.logEmpty}</div>}
        {lines.map((l, i) => {
          const isHit = hitSet.has(i);
          return (
            <div key={i} data-ln={i} className={[s.ln, l.level === "error" ? s.err : l.level === "warn" ? s.warn : l.level === "system" ? s.sys : "", isHit ? s.hit : "", isHit && hits[cursor] === i ? s.cur : ""].join(" ")}>
              <span className={s.n}>{i + 1}</span>
              <span className={s.c}>{renderText(l.text, isHit)}</span>
            </div>
          );
        })}
        {endNote && <div className={s.end}>{endNote}</div>}
      </div>
    </div>
  );
}
