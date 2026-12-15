import { useLayoutEffect, useReducer, useRef, useState, type KeyboardEvent } from "react";
import type { LogLine } from "./LogViewer";
import { PAGE, previousStart, RowHeights } from "./logWindow";

function initial(lines: LogLine[], running?: boolean) {
  const first = Math.max(0, lines.length - PAGE);
  return {
    lines,
    running,
    first,
    follow: !!running,
    row: first,
    within: 0,
    scrollTop: 0,
    heights: new RowHeights(),
    width: 0,
    wrap: true,
    requested: false,
    query: "",
    cursor: 0,
    selected: undefined as number | undefined,
    // 一次性定位持续到目标窗口已经挂载、测量并修正占位高度。
    align: "start" as "start" | "end" | "hit" | undefined,
  };
}

type WindowState = ReturnType<typeof initial>;

function select(log: WindowState, hits: number[], index: number) {
  log.cursor = index;
  log.selected = hits[index];
  if (log.selected === undefined) return;
  log.follow = false;
  log.align = "hit";
  if (log.selected < log.first) {
    const pages = Math.ceil((log.first - log.selected) / PAGE);
    log.first = Math.max(0, log.first - pages * PAGE);
  }
}

// 记录“行号 + 行内偏移”，换行、尺寸变化和前插均以这条记录为准。
function remember(log: WindowState, el: HTMLDivElement, header: HTMLDivElement) {
  log.scrollTop = el.scrollTop;
  const y = log.heights.top(log.first) + el.scrollTop - header.offsetHeight;
  log.row = log.heights.at(y, log.first, log.lines.length);
  log.within = y - log.heights.top(log.row);
}

export function useLogWindow(
  lines: LogLine[],
  running: boolean | undefined,
  wrap: boolean,
  query: string,
  hits: number[],
) {
  const scroll = useRef<HTMLDivElement>(null);
  const header = useRef<HTMLDivElement>(null);
  const rows = useRef<HTMLDivElement>(null);
  const state = useRef<WindowState | null>(null);
  if (!state.current) state.current = initial(lines, running);
  const log = state.current;
  const [revision, update] = useReducer((n: number) => n + 1, 0);
  const [view, setView] = useState(() => ({
    first: log.first,
    cursor: 0,
    follow: log.follow,
    ...log.heights.range(log.first, lines.length, log.follow ? lines.length : log.first, 400),
  }));

  useLayoutEffect(() => {
    const el = scroll.current!;
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => update()) : undefined;
    observer?.observe(el);
    observer?.observe(header.current!);
    observer?.observe(rows.current!);
    window.addEventListener("resize", update);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", update);
    };
  }, []);

  useLayoutEffect(() => {
    const el = scroll.current!;
    if (log.lines !== lines) {
      const added = previousStart(log.lines, lines, log.requested);
      if (added === undefined) {
        Object.assign(log, initial(lines, running));
      } else if (added) {
        log.row += added;
        if (log.selected !== undefined) log.selected += added;
        log.first = log.first ? log.first + added : Math.max(0, added - PAGE);
        log.heights = new RowHeights();
        log.requested = false;
      }
      log.lines = lines;
    }
    if (running !== log.running) {
      // 正在跟随时让最后的结果和退出码进入视口，已暂停的读者留在原处。
      if (log.follow) log.align = "end";
      log.running = running;
      log.follow = !!running;
    }
    if (query !== log.query) {
      log.query = query;
      select(log, hits, 0);
    } else if (hits[log.cursor] !== log.selected) {
      log.cursor = log.selected === undefined ? 0 : Math.max(0, hits.indexOf(log.selected));
      log.selected = hits[log.cursor];
    }

    if (log.width !== el.clientWidth || log.wrap !== wrap) {
      log.width = el.clientWidth;
      log.wrap = wrap;
      log.heights = new RowHeights();
    }
    for (const row of rows.current!.querySelectorAll<HTMLElement>("[data-ln]")) {
      log.heights.measure(Number(row.dataset.ln), row.offsetHeight);
    }

    const height = el.clientHeight || 400;
    const bottom = log.follow || log.align === "end";
    const target = log.align === "hit" ? log.selected : undefined;
    const row = bottom ? lines.length : (target ?? log.row);
    const range = log.heights.range(log.first, lines.length, row, height);
    if (
      range.from !== view.from ||
      range.to !== view.to ||
      range.before !== view.before ||
      range.after !== view.after ||
      view.first !== log.first ||
      log.cursor !== view.cursor ||
      log.follow !== view.follow
    ) {
      setView({ ...range, first: log.first, cursor: log.cursor, follow: log.follow });
      return;
    }

    if (bottom) {
      el.scrollTop = el.scrollHeight;
    } else if (target !== undefined) {
      const mark = rows.current!.querySelector<HTMLElement>(`[data-ln="${target}"] mark`);
      if (mark && mark.getClientRects().length) {
        const box = el.getBoundingClientRect();
        const hit = mark.getClientRects()[0];
        el.scrollTop += hit.top - box.top - (el.clientHeight - hit.height) / 2;
        if (!wrap && (hit.left < box.left || hit.right > box.right)) {
          el.scrollLeft += hit.left - box.left - Math.max(0, (el.clientWidth - hit.width) / 2);
        }
      } else {
        el.scrollTop = header.current!.offsetHeight + log.heights.top(target) - log.heights.top(log.first);
      }
    } else if (log.align === "start") {
      el.scrollTop = 0;
    } else {
      const y = log.heights.top(log.row) - log.heights.top(log.first);
      const offset = Math.min(log.within, log.heights.top(log.row + 1) - log.heights.top(log.row) - 1);
      const top = header.current!.offsetHeight + y + offset;
      if (Math.abs(el.scrollTop - top) > 0.5) el.scrollTop = top;
    }
    log.align = undefined;
    remember(log, el, header.current!);
    // 定位后改以实际顶行计算窗口，避免命中行上方出现空隙。
    if (!log.follow && log.row !== row) update();
  }, [lines, running, wrap, query, hits, view, revision, log]);

  function onScroll() {
    const el = scroll.current!;
    if (log.scrollTop === el.scrollTop) return;
    const pause = log.follow && el.scrollTop < log.scrollTop;
    if (pause) log.follow = false;
    const previous = log.row;
    remember(log, el, header.current!);
    if (!log.follow && el.scrollTop > 0 && el.scrollHeight - el.clientHeight - el.scrollTop < 1) log.align = "end";
    if (pause || previous !== log.row || log.align) update();
  }

  function onKeyDown(e: KeyboardEvent<HTMLDivElement>) {
    if (e.target !== e.currentTarget || e.altKey || e.metaKey || e.shiftKey) return;
    if (e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    // 直接定位，防止浏览器平滑滚动被新测出的行高打断。
    if (e.key === "Home") {
      log.follow = false;
      log.row = log.first;
      log.align = "start";
    } else log.align = "end";
    update();
  }

  function earlier(onLoadEarlier?: () => void) {
    log.follow = false;
    if (log.first) log.first = Math.max(0, log.first - PAGE);
    else if (onLoadEarlier) {
      log.requested = true;
      onLoadEarlier();
    }
    update();
  }

  function follow(value: boolean) {
    log.follow = value;
    update();
  }

  function next(backward: boolean) {
    if (!hits.length) return;
    select(log, hits, (log.cursor + (backward ? -1 : 1) + hits.length) % hits.length);
    update();
  }

  return { scroll, header, rows, view, onScroll, onKeyDown, earlier, follow, next };
}
