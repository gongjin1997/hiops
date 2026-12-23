import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { LoginStage } from "../stage/LoginStage";
import { DURATION } from "../stage/timeline";
import { msg } from "@/i18n";

const T = msg.auth.stage;
const modes = new EventTarget();
let wide = true,
  reduce = false;
const net = Object.assign(new EventTarget(), { saveData: false });
const drawing = () => document.querySelector("aside [data-part='world']")?.closest("svg") ?? null;
const bar = () => Number(/scaleX\(([\d.e-]+)\)/.exec(document.querySelector<HTMLElement>("aside [aria-hidden] > span[style]")?.style.transform ?? "")?.[1] ?? 0) * DURATION;
const button = (name: string) => screen.getByRole("button", { name });
const change = (target: EventTarget = modes) =>
  act(() => {
    target.dispatchEvent(new Event("change"));
  });
const initialConnection = Object.getOwnPropertyDescriptor(navigator, "connection");

// 逐帧时钟：advance(秒) 按每帧 40 毫秒走，动画每次都能画
let clock = 0;
let queue = new Map<number, FrameRequestCallback>();
const advance = (seconds: number) =>
  act(() => {
    for (let i = 0; i <= seconds * 25; i++) {
      clock += 40;
      const due = [...queue.values()];
      queue = new Map();
      due.forEach((run) => run(clock));
    }
  });

beforeEach(() => {
  wide = true;
  reduce = false;
  net.saveData = false;
  clock = 0;
  queue = new Map();
  let id = 0;
  vi.stubGlobal("requestAnimationFrame", (run: FrameRequestCallback) => (queue.set(++id, run), id));
  vi.stubGlobal("cancelAnimationFrame", (key: number) => queue.delete(key));
  Object.defineProperty(navigator, "connection", { value: net, configurable: true });
  vi.stubGlobal("matchMedia", (q: string) => Object.assign(modes, { matches: q.includes("min-width") ? wide : reduce }));
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  if (initialConnection) Object.defineProperty(navigator, "connection", initialConnection);
  else Reflect.deleteProperty(navigator, "connection");
});

it("会话检查和窄屏不画；减少动效只放静帧，不逐帧更新", () => {
  const app = render(<LoginStage active={false} />);
  expect(document.querySelector("svg")).toBeNull();
  wide = false;
  change();
  app.rerender(<LoginStage active />);
  expect(document.querySelector("aside")).toBeNull();
  wide = true;
  reduce = true;
  change();
  expect(screen.getByRole("img", { name: T.overview }).contains(drawing())).toBe(true);
  expect(screen.queryByRole("button")).toBeNull();
  expect(queue.size).toBe(0);
  reduce = false;
  change();
  expect(button(T.pause)).toBeTruthy();
  wide = false;
  change();
  expect(document.querySelector("aside")).toBeNull();
  expect(queue.size).toBe(0);
});

it("省流量随连接变化生效，正在放的动画停下来换成静帧", () => {
  render(<LoginStage active />);
  const playing = drawing()!;
  expect(queue.size).toBe(1);
  net.saveData = true;
  change(net);
  expect(playing.isConnected).toBe(false);
  expect(queue.size).toBe(0);
  expect(screen.getByRole("img", { name: T.overview })).toBeTruthy();
});

it("可以暂停、继续，放完能重播，重新渲染沿用同一画面；没有视频、画布和外部图片", () => {
  const app = render(<LoginStage active />);
  const picture = drawing();
  expect(document.querySelector("canvas,video,img")).toBeNull();
  advance(2);
  const at = bar();
  expect(at).toBeGreaterThan(1.8);
  fireEvent.click(button(T.pause));
  advance(2);
  expect(bar()).toBe(at);
  fireEvent.click(button(T.play));
  advance(DURATION);
  expect(bar()).toBe(DURATION);
  expect(queue.size).toBe(0);
  fireEvent.click(button(T.replay));
  expect(bar()).toBe(0);
  app.rerender(<LoginStage active={false} />);
  app.rerender(<LoginStage active />);
  expect(drawing()).toBe(picture);
  expect(button(T.pause)).toBeTruthy();
});

it("页面隐藏时暂停，回来时只恢复用户原本要求播放的动画", () => {
  let hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  const visibility = (value: boolean) => {
    hidden = value;
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
  };
  render(<LoginStage active />);
  visibility(true);
  expect(queue.size).toBe(0);
  visibility(false);
  expect(queue.size).toBe(1);
  fireEvent.click(button(T.pause));
  visibility(true);
  visibility(false);
  expect(button(T.play)).toBeTruthy();
  expect(queue.size).toBe(0);
});
