import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { msg } from "@/i18n";
import { LogViewer, toLogLines, type LogLine, type LogViewerProps } from "../LogViewer";
import { previousStart, RowHeights } from "../logWindow";

const words = msg.common;
const make = (size: number, start = 0) => Array.from({ length: size }, (_, i) => ({ text: "line-" + (start + i) }));
const region = () => screen.getByRole("log", { name: "日志" });
const rows = () => region().querySelectorAll<HTMLElement>("[data-ln]");
const first = () => Number(rows()[0].dataset.ln);
const last = () => Number(Array.from(rows()).at(-1)?.dataset.ln);
const older = () => screen.getByRole("button", { name: words.logEarlier });
const search = () => screen.getByRole("textbox", { name: words.logSearch });
const follow = () => screen.getByRole("switch", { name: words.logFollow });
const home = () => fireEvent.keyDown(region(), { key: "Home" });
const end = () => fireEvent.keyDown(region(), { key: "End" });
const selected = () => region().querySelector<HTMLElement>('[aria-current="true"]');
const find = (value: string) => fireEvent.change(search(), { target: { value } });
function enter(shiftKey = false) {
  const key = { key: "Enter", keyCode: 13, shiftKey };
  fireEvent.keyDown(search(), key);
  fireEvent.keyUp(search(), key);
}
function mount(lines: LogLine[], props: Partial<LogViewerProps> = {}) {
  const tree = () => (
    <ConfigProvider theme={{ token: { motion: false } }}>
      <App>
        <LogViewer ariaLabel="日志" lines={lines} {...props} />
      </App>
    </ConfigProvider>
  );
  const el = render(tree());
  return (next: Partial<LogViewerProps>) => {
    props = { ...props, ...next };
    el.rerender(tree());
  };
}

// jsdom 不排版。固定测试视口并读回真实挂载行与上下占位的合计，换行像素另在浏览器测。
beforeEach(() => {
  vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(function (this: Element) {
    return this.getAttribute("role") === "log" ? 200 : 0;
  });
  vi.spyOn(Element.prototype, "scrollHeight", "get").mockImplementation(function (this: Element) {
    if (this.getAttribute("role") !== "log") return 0;
    return (
      Array.from(this.children).reduce(
        (height, el) => height + (parseFloat((el as HTMLElement).style.height) || 0),
        0,
      ) +
      this.querySelectorAll("[data-ln]").length * 20
    );
  });
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("保留原换行、系统标记、警告和错误识别", () => {
  expect(toLogLines("start\r\nwarn\n失败\n", (line) => line === "start")).toEqual([
    { text: "start", level: "system" },
    { text: "warn", level: "warn" },
    { text: "失败", level: "error" },
    { text: "", level: "info" },
  ]);
});
it("空态、执行中和小日志保留语义及终态内容", () => {
  const set = mount([]);
  expect(screen.getByText(words.logEmpty)).toBeTruthy();
  expect(rows()).toHaveLength(0);
  set({ running: true });
  expect(screen.getByText(words.loading)).toBeTruthy();
  set({ running: false, lines: make(3), endNote: "退出码 0" });
  expect(rows()).toHaveLength(3);
  expect(screen.getByText("退出码 0")).toBeTruthy();
  expect(region().getAttribute("aria-live")).toBe("off");
  expect(screen.queryByText(words.logEarlier)).toBeNull();
});
it.each([1, 20, 2000, 2001, 2022, 12000, 100000])("%i 行默认末页，首尾和 DOM 上界", (size) => {
  mount(make(size));
  expect(first()).toBe(Math.max(0, size - 2000));
  expect(rows().length).toBeLessThanOrEqual(23);
  expect(Boolean(screen.queryByText(words.logEarlier))).toBe(size > 2000);
  end();
  expect(last()).toBe(size - 1);
  expect(rows().length).toBeLessThanOrEqual(23);
  home();
  expect(first()).toBe(Math.max(0, size - 2000));
});
it("真实空数组收到首批大日志后仍从最后 2000 行开始", () => {
  const set = mount([]);
  set({ lines: make(3030) });
  expect(first()).toBe(1030);
  set({ lines: make(15) });
  expect(first()).toBe(0);
  expect(last()).toBe(14);
});
it("本地先逐页前翻，已读行保位，再按外部入口请求；加载中不重入", () => {
  const onLoadEarlier = vi.fn();
  const lines = make(6500);
  const set = mount(lines, { hasEarlier: true, onLoadEarlier });
  for (const start of [2500, 500, 0]) {
    const old = first();
    fireEvent.click(older());
    expect(region().scrollTop).toBe((old - start) * 20);
    expect(onLoadEarlier).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(region());
    home();
    expect(first()).toBe(start);
  }
  fireEvent.click(older());
  set({ loadingEarlier: true });
  fireEvent.click(older());
  expect(onLoadEarlier).toHaveBeenCalledOnce();
  set({ loadingEarlier: false, hasEarlier: false, lines: [...make(70, -70), ...make(6500)] });
  expect(region().scrollTop).toBe(1400);
  expect(screen.queryByText(words.logEarlier)).toBeNull();
});
it("外部大批前插只展开相邻页，其余仍在本地", () => {
  const lines = make(30),
    load = vi.fn();
  const set = mount(lines, { hasEarlier: true, onLoadEarlier: load });
  fireEvent.click(older());
  set({ lines: [...make(2300, -2300), ...lines], hasEarlier: false });
  expect(region().scrollTop).toBe(40000);
  home();
  expect(first()).toBe(300);
  fireEvent.click(older());
  home();
  expect(first()).toBe(0);
  expect(load).toHaveBeenCalledOnce();
});
it("没有回调或没有更多标记不伪造分页操作", () => {
  const set = mount(make(20), { hasEarlier: true });
  expect(screen.queryByText(words.logEarlier)).toBeNull();
  set({ hasEarlier: false, onLoadEarlier: vi.fn() });
  expect(screen.queryByText(words.logEarlier)).toBeNull();
});
it("运行中追加跟随，上滚立即停，重新启用回到底部，终态停止", () => {
  const set = mount(make(3000), { running: true });
  expect(last()).toBe(2999);
  set({ lines: make(3010) });
  expect(last()).toBe(3009);
  const el = region();
  el.scrollTop = 1000;
  fireEvent.scroll(el);
  expect(follow().getAttribute("aria-checked")).toBe("false");
  const index = first();
  set({ lines: make(3150) });
  expect(first()).toBe(index);
  expect(el.scrollTop).toBe(1000);
  fireEvent.click(follow());
  expect(last()).toBe(3149);
  set({ running: false, lines: make(3152), endNote: "退出码 0" });
  expect(last()).toBe(3151);
  expect(follow().getAttribute("aria-checked")).toBe("false");
  expect(screen.getByText("退出码 0")).toBeTruthy();
});
it("暂停后在行中途前插，追加和终态不夺走位置", () => {
  const lines = make(1800);
  const set = mount(lines, { running: true });
  const el = region();
  el.scrollTop = 2031;
  fireEvent.scroll(el);
  set({ lines: [...make(9, -9), ...lines] });
  expect(el.scrollTop).toBe(2211);
  set({ lines: make(2000, -9), running: false });
  expect(el.scrollTop).toBe(2211);
});
it("跨本地窗口查找，首个命中、回车循环、反向与全部文字高亮", () => {
  const lines = make(10000);
  for (const i of [0, 3210, 9999]) lines[i] = { text: "[Ab.*] [ab.*]" };
  const load = vi.fn();
  mount(lines, { running: true, hasEarlier: true, onLoadEarlier: load });
  find("[ab.*]");
  expect(follow().getAttribute("aria-checked")).toBe("false");
  for (const index of [0, 3210, 9999, 0]) {
    expect(selected()?.dataset.ln).toBe(String(index));
    expect(selected()?.querySelectorAll("mark")).toHaveLength(2);
    expect(rows().length).toBeLessThanOrEqual(23);
    enter();
  }
  enter(true);
  expect(selected()?.dataset.ln).toBe("0");
  expect(load).not.toHaveBeenCalled();
  find("absent");
  expect(screen.getByText("0 / 0")).toBeTruthy();
  enter();
  expect(selected()).toBeNull();
  find("");
  expect(region().querySelector("mark")).toBeNull();
});
it("输入法预编辑不触发搜索，提交文字后才定位", () => {
  mount(make(3000), { running: true });
  fireEvent.compositionStart(search());
  find("line-0");
  expect(selected()).toBeNull();
  expect(follow().getAttribute("aria-checked")).toBe("true");
  fireEvent.compositionEnd(search());
  expect(selected()?.dataset.ln).toBe("0");
  expect(follow().getAttribute("aria-checked")).toBe("false");
});
it("本地历史可用时不显示调用方加载动画", () => {
  const load = vi.fn();
  mount(make(2800), { hasEarlier: true, loadingEarlier: true, onLoadEarlier: load });
  expect(older().getAttribute("aria-busy")).toBe("false");
  fireEvent.click(older());
  expect(load).not.toHaveBeenCalled();
  expect(older().getAttribute("aria-busy")).toBe("true");
});
it("前插同词后仍定位原行，替换日志后重置过期游标", () => {
  const lines = make(50);
  const set = mount(lines);
  find("line-");
  enter();
  set({ lines: [...make(5, -5), ...lines] });
  expect(selected()?.dataset.ln).toBe("6");
  expect(screen.getByText("7 / 55")).toBeTruthy();
  set({ lines: make(2, 500) });
  expect(selected()?.dataset.ln).toBe("0");
  expect(screen.getByText("1 / 2")).toBeTruthy();
});
it("换行与全屏开关、Esc 退出，键盘可达日志区", () => {
  mount(make(45), { bordered: true });
  expect(region().tabIndex).toBe(0);
  const toggle = screen.getByRole("switch", { name: words.logWrap });
  fireEvent.click(toggle);
  expect(toggle.getAttribute("aria-checked")).toBe("false");
  fireEvent.click(screen.getByRole("button", { name: words.fullscreen }));
  expect(screen.getByRole("button", { name: words.exitFullscreen })).toBeTruthy();
  fireEvent.keyDown(region(), { key: "Escape" });
  expect(screen.getByRole("button", { name: words.fullscreen })).toBeTruthy();
});
it("复制包含本地未展开的内容，不调用历史接口", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined),
    load = vi.fn();
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const lines = make(9001);
  mount(lines, { hasEarlier: true, onLoadEarlier: load });
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: words.copy }));
  });
  expect(writeText).toHaveBeenCalledWith(lines.map((l) => l.text).join("\n"));
  expect(load).not.toHaveBeenCalled();
});
it("高度索引处理实测行、重复量测、缩小、跨页和很长的折行", () => {
  const heights = new RowHeights();
  heights.measure(3, 100);
  heights.measure(3, 100);
  heights.measure(50, 1200);
  expect(heights.top(3)).toBe(60);
  expect(heights.top(4)).toBe(160);
  expect(heights.at(159, 0, 100)).toBe(3);
  expect(heights.at(160, 0, 100)).toBe(4);
  expect(heights.at(2250, 0, 100)).toBe(50);
  expect(heights.top(100)).toBe(3260);
  heights.measure(3, 20);
  expect(heights.top(100)).toBe(3180);
  expect(heights.at(0, 55, 100)).toBe(55);
});
it("全量高度对照与可见范围内的连续性", () => {
  const heights = new RowHeights();
  const sizes = Array.from({ length: 4001 }, (_, i) => (i % 7 === 0 ? 20 * (1 + (i % 30)) : 20));
  sizes.forEach((h, i) => heights.measure(i, h));
  let sum = 0;
  sizes.forEach((h, i) => {
    if (heights.top(i) !== sum || heights.at(sum + h - 1, 0, sizes.length) !== i) throw Error(String(i));
    sum += h;
  });
  for (const start of [0, 15, 1999, 2000, 3999, 4000]) {
    const page = heights.range(15, sizes.length, Math.max(start, 15), 398);
    expect(page.to - page.from).toBeLessThanOrEqual(33);
    expect(page.before + heights.top(page.to) - heights.top(page.from) + page.after).toBe(sum - heights.top(15));
  }
});
it("区分新旧对象、纯前插、追加、前后同时变化和替换", () => {
  const lines = make(4);
  expect(previousStart(lines, make(5), false)).toBe(0);
  expect(previousStart(lines, make(7, -3), false)).toBe(3);
  expect(previousStart(lines, [...make(2, -2), ...lines, ...make(3, 5)], true)).toBe(2);
  expect(previousStart(lines, make(9, -2), true)).toBe(2);
  expect(previousStart(lines, make(5, 3), false)).toBeUndefined();
  expect(previousStart(lines, make(2), true)).toBeUndefined();
  const same = [{ text: "a" }];
  expect(previousStart(same, [{ text: "a" }, { text: "a" }], true)).toBe(1);
  expect(previousStart(same, [{ text: "a" }, { text: "a" }], false)).toBe(0);
});

it.each([false, true])("前后同批变化且对象重建，跳过首尾相同但中间不匹配的候选，已请求 %s", (requested) => {
  const lines = ["----", "A", "----", "----"].map((text) => ({ text }));
  const next = ["H", "----", "----", "A", "----", "----", "B"].map((text) => ({ text }));
  expect(previousStart(lines, next, requested)).toBe(2);
  next[1] = lines[0];
  expect(previousStart(lines, next, requested)).toBe(2);
  next[3] = { text: "替换" };
  expect(previousStart(lines, next, requested)).toBeUndefined();
});

it("在中间多次匹配时优先复用旧对象，重建的行必须连同级别完整匹配", () => {
  const lines: LogLine[] = [{ text: "-" }, { text: "A", level: "warn" }, { text: "-" }];
  const copy = lines.map((line) => ({ ...line }));
  const next: LogLine[] = [{ text: "H" }, ...copy, ...lines, { text: "B" }];
  expect(previousStart(lines, next, true)).toBe(4);
  const cloned = next.map((line) => ({ ...line }));
  expect(previousStart(lines, cloned, false)).toBe(1);
  cloned[2].level = "error";
  expect(previousStart(lines, cloned, false)).toBe(4);
  cloned[5].level = "info";
  expect(previousStart(lines, cloned, true)).toBeUndefined();
});

it("长重复前缀按输入长度限制读取次数", () => {
  const size = 4096;
  let reads = 0;
  const line = (text: string) => ({
    get text() {
      reads++;
      return text;
    },
  });
  const old = Array.from({ length: size }, (_, i) => line(i === size - 2 ? "A" : "-"));
  const next = [...Array.from({ length: size }, () => line("-")), ...old.map((l) => line(l.text)), line("B")];
  reads = 0;
  expect(previousStart(old, next, true)).toBe(size);
  expect(reads).toBeLessThan(12 * (old.length + next.length));
});

it.each([
  [1600, true],
  [1600, false],
  [6500, true],
  [6500, false],
] as const)("重复分隔行中保留原行、偏移、暂停状态和单次回调，%i 行，运行中 %s", (size, running) => {
  const lines = make(size);
  for (const i of [0, size - 2, size - 1]) lines[i] = { text: "----" };
  const load = vi.fn();
  const set = mount(lines, { hasEarlier: true, running, onLoadEarlier: load });
  home();
  for (let left = size; left > 2000; left -= 2000) {
    fireEvent.click(older());
    home();
  }
  expect(load).not.toHaveBeenCalled();
  fireEvent.click(older());
  set({ loadingEarlier: true });
  const el = region();
  el.scrollTop = 349 * 20 + 11;
  fireEvent.scroll(el);
  expect(follow().getAttribute("aria-checked")).toBe("false");
  const next = [{ text: "H" }, { text: "----" }, ...lines.map((line) => ({ ...line })), { text: "B" }];
  set({ lines: next, hasEarlier: false, loadingEarlier: false });
  expect(el.scrollTop).toBe(351 * 20 + 11);
  expect(el.querySelector('[data-ln="351"]')?.lastElementChild?.textContent).toBe("line-349");
  expect(follow().getAttribute("aria-checked")).toBe("false");
  expect(load).toHaveBeenCalledOnce();
  expect(rows().length).toBeLessThanOrEqual(23);
});

it("确实替换日志时重置已暂停的运行窗口", () => {
  const lines = make(1600);
  const set = mount(lines, { running: true });
  home();
  expect(follow().getAttribute("aria-checked")).toBe("false");
  set({ lines: make(1603, 5000) });
  expect(last()).toBe(1602);
  expect(follow().getAttribute("aria-checked")).toBe("true");
});
