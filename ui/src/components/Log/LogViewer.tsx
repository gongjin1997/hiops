// 日志（DESIGN.md 5.16）：查找、换行、跟随、复制、下载全部、全屏；错误行、警告行着色；大日志先载入最后 2,000 行。
import { useMemo, useRef, useState, type ReactNode } from "react";
import { App, Button, Input, Switch } from "antd";
import { Copy, Download, Maximize, Minimize, Search } from "lucide-react";
import { msg } from "@/i18n";
import { useLogWindow } from "./useLogWindow";
import s from "./log.module.css";
import { copyText } from "@/lib/compat/clipboard";
import { IconButton } from "@/foundation";

export type LogLevel = "error" | "warn" | "system" | "info";
export interface LogLine {
  text: string;
  level?: LogLevel;
}

const ERR = /\b(error|fatal|failed|failure|exception|panic)\b|错误|失败|异常/i;
const WARN = /\b(warn|warning)\b|警告/i;

/** 没有标级别的行按关键字判断错误、警告。 */
export function toLogLines(text: string, system?: (line: string) => boolean): LogLine[] {
  return text
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map((t) => ({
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
  /** 没有日志时正文里的说明；不传时执行中写“加载中”，否则写“暂无日志” */
  empty?: ReactNode;
  ariaLabel: string;
}

export function LogViewer({
  lines,
  running,
  endNote,
  hasEarlier,
  onLoadEarlier,
  loadingEarlier,
  filename = "log.txt",
  bordered,
  title,
  empty,
  ariaLabel,
}: LogViewerProps) {
  const { message } = App.useApp();
  const composing = useRef(false);
  const [q, setQ] = useState("");
  const [wrap, setWrap] = useState(true);
  const [full, setFull] = useState(false);
  const query = q.trim();
  const pattern = useMemo(
    () => (query ? new RegExp("(" + query.replace(/[.*+?^${}|[\]\\]/g, "\\$&") + ")", "iu") : null),
    [query],
  );
  const hits = useMemo(() => {
    const out: number[] = [];
    if (pattern)
      lines.forEach((line, i) => {
        if (pattern.test(line.text)) out.push(i);
      });
    return out;
  }, [lines, pattern]);
  const { scroll, header, rows, view, onScroll, onKeyDown, earlier, follow, next } = useLogWindow(
    lines,
    running,
    wrap,
    query,
    hits,
  );
  const current = hits[view.cursor];
  const loading = view.first === 0 && !!loadingEarlier;
  const all = () => lines.map((line) => line.text).join("\n");
  const copy = async () => {
    if (await copyText(all())) void message.success(msg.common.copied);
    else void message.error(msg.common.errors.operationFailed(0));
  };
  const download = () => {
    const url = URL.createObjectURL(new Blob([all()], { type: "text/plain;charset=utf-8" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <div
      className={[s.box, bordered ? s.bordered : "", full ? s.full : ""].join(" ")}
      onKeyDown={(e) => {
        if (full && e.key === "Escape") {
          e.stopPropagation();
          setFull(false);
        }
      }}
    >
      <div className={s.bar}>
        {title}
        <Input
          size="small"
          className={s.search}
          prefix={<Search size={14} aria-hidden />}
          placeholder={msg.common.logSearch}
          aria-label={msg.common.logSearch}
          allowClear
          onCompositionStart={() => {
            composing.current = true;
          }}
          onCompositionEnd={(e) => {
            composing.current = false;
            setQ(e.currentTarget.value);
          }}
          onChange={(e) => {
            if (!composing.current) setQ(e.target.value);
          }}
          onPressEnter={(e) => {
            if (composing.current || e.nativeEvent.isComposing) return;
            e.preventDefault();
            next(e.shiftKey);
          }}
        />
        {query && (
          <span className={s.count} aria-live="polite">
            {hits.length ? `${view.cursor + 1} / ${hits.length}` : "0 / 0"}
          </span>
        )}
        <label className={s.switch}>
          <Switch size="small" checked={wrap} onChange={setWrap} />
          {msg.common.logWrap}
        </label>
        {running !== undefined && (
          <label className={s.switch}>
            <Switch size="small" checked={view.follow} onChange={follow} />
            {msg.common.logFollow}
          </label>
        )}
        <div className={s.right}>
          <IconButton
            size="small"
            label={msg.common.copy}
            icon={<Copy size={14} aria-hidden />}
            onClick={() => void copy()}
          />
          <IconButton
            size="small"
            label={msg.common.logDownload}
            icon={<Download size={14} aria-hidden />}
            onClick={download}
          />
          <IconButton
            size="small"
            label={full ? msg.common.exitFullscreen : msg.common.fullscreen}
            icon={full ? <Minimize size={14} aria-hidden /> : <Maximize size={14} aria-hidden />}
            onClick={() => setFull((v) => !v)}
          />
        </div>
      </div>
      <div
        ref={scroll}
        className={[s.scroll, wrap ? s.wrapOn : ""].join(" ")}
        onScroll={onScroll}
        onKeyDown={onKeyDown}
        role="log"
        aria-label={ariaLabel}
        aria-live={running && view.follow ? "polite" : "off"}
        tabIndex={0}
      >
        <div ref={header} className={s.header}>
          {(view.first > 0 || (hasEarlier && onLoadEarlier)) && (
            <div className={s.earlier}>
              <Button
                size="small"
                aria-label={msg.common.logEarlier}
                aria-busy={loading}
                loading={loading}
                disabled={loading}
                onClick={() => {
                  scroll.current?.focus({ preventScroll: true });
                  earlier(onLoadEarlier);
                }}
              >
                {msg.common.logEarlier}
              </Button>
            </div>
          )}
        </div>
        {lines.length === 0 && <div className={s.empty}>{empty ?? (running ? msg.common.loading : msg.common.logEmpty)}</div>}
        <div aria-hidden="true" style={{ height: view.before }} />
        <div ref={rows}>
          {lines.slice(view.from, view.to).map((line, index) => {
            const i = view.from + index;
            const level =
              line.level === "error" ? s.err : line.level === "warn" ? s.warn : line.level === "system" ? s.sys : "";
            const parts = pattern ? line.text.split(pattern) : null;
            const hit = parts && parts.length > 1;
            return (
              <div
                key={i}
                data-ln={i}
                aria-current={i === current || undefined}
                className={[s.ln, level, hit ? s.hit : "", i === current ? s.cur : ""].join(" ")}
              >
                <span className={s.n}>{i + 1}</span>
                <span className={s.c}>
                  {hit ? parts.map((part, j) => (j % 2 ? <mark key={j}>{part}</mark> : part)) : line.text || " "}
                </span>
              </div>
            );
          })}
        </div>
        <div aria-hidden="true" style={{ height: view.after }} />
        {endNote && <div className={s.end}>{endNote}</div>}
      </div>
    </div>
  );
}
