import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { LoginStage } from "../stage/LoginStage";
import { msg } from "@/i18n";

const T = msg.auth.stage;
const modes = new EventTarget();
let wide = true,
  reduce = false;
const net = Object.assign(new EventTarget(), { saveData: false });
const play = vi.fn<() => Promise<void>>();
const gl = vi.fn();
const probe = vi.fn();
const getMovie = () => document.querySelector("video")!;
const button = (name: string) => screen.getByRole("button", { name });
const change = () =>
  act(() => {
    modes.dispatchEvent(new Event("change"));
  });
const initialConnection = Object.getOwnPropertyDescriptor(navigator, "connection");

beforeEach(() => {
  wide = true;
  reduce = false;
  net.saveData = false;
  Object.defineProperty(navigator, "connection", { value: net, configurable: true });
  vi.stubGlobal("matchMedia", (q: string) => Object.assign(modes, { matches: q.includes("min-width") ? wide : reduce }));
  gl.mockReturnValue(null);
  probe.mockImplementation(() => "probably");
  play.mockResolvedValue(undefined);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(gl);
  vi.spyOn(HTMLMediaElement.prototype, "canPlayType").mockImplementation(probe);
  vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(play);
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
  vi.spyOn(HTMLMediaElement.prototype, "load").mockImplementation(() => {});
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.resetAllMocks();
  vi.unstubAllGlobals();
  if (initialConnection) Object.defineProperty(navigator, "connection", initialConnection);
  else Reflect.deleteProperty(navigator, "connection");
});

it("会话检查、窄屏和减少动效不创建上下文或视频", async () => {
  const app = render(<LoginStage active={false} />);
  expect(document.querySelector("canvas,video,img")).toBeNull();
  wide = false;
  change();
  app.rerender(<LoginStage active />);
  expect(document.querySelector("aside")).toBeNull();
  wide = true;
  reduce = true;
  change();
  expect(screen.getByAltText(T.overview)).toBeTruthy();
  expect(gl).not.toHaveBeenCalled();
  expect(probe).not.toHaveBeenCalled();
  reduce = false;
  change();
  await waitFor(() => expect(getMovie()).toBeTruthy());
  wide = false;
  change();
  expect(document.querySelector("aside")).toBeNull();
});
it("省流量随连接变化生效，已挂载视频移除地址并停止", async () => {
  net.saveData = true;
  render(<LoginStage active />);
  expect(screen.getByAltText(T.overview)).toBeTruthy();
  expect(gl).not.toHaveBeenCalled();
  net.saveData = false;
  act(() => {
    net.dispatchEvent(new Event("change"));
  });
  await waitFor(() => expect(getMovie()).toBeTruthy());
  const first = getMovie();
  net.saveData = true;
  act(() => {
    net.dispatchEvent(new Event("change"));
  });
  expect(first.hasAttribute("src")).toBe(false);
  expect(first.pause).toHaveBeenCalled();
  expect(screen.getByAltText(T.overview)).toBeTruthy();
});
it("单独载入静音、页内的 MP4。拒绝自动播放时允许手动播放、暂停和重播", async () => {
  play.mockRejectedValueOnce(new DOMException("blocked", "NotAllowedError"));
  render(<LoginStage active />);
  await waitFor(() => expect(getMovie()?.src).toMatch(/\.mp4/));
  const v = getMovie();
  expect(v.muted && v.playsInline && v.defaultMuted).toBe(true);
  expect(document.querySelector("source,img,canvas")).toBeNull();
  fireEvent.loadedData(v);
  fireEvent.click(await screen.findByRole("button", { name: T.play }));
  expect(play).toHaveBeenCalledTimes(2);
  fireEvent.click(button(T.pause));
  expect(v.pause).toHaveBeenCalled();
  fireEvent.click(button(T.play));
  v.currentTime = 24;
  fireEvent.ended(v);
  fireEvent.click(button(T.replay));
  expect(v.currentTime).toBe(0);
  expect(play).toHaveBeenCalledTimes(4);
});
it("创建异常按顺序尝试两种视频，第二次失败才显示海报", async () => {
  gl.mockImplementation(() => {
    throw Error("no context");
  });
  render(<LoginStage active />);
  await waitFor(() => expect(getMovie()?.src).toMatch(/\.mp4/));
  const first = getMovie();
  fireEvent.error(first);
  expect(first.hasAttribute("src")).toBe(false);
  expect(getMovie().src).toMatch(/\.webm/);
  expect(document.querySelectorAll("video")).toHaveLength(1);
  expect(document.querySelector("img")).toBeNull();
  fireEvent.error(getMovie());
  expect(getMovie()).toBeNull();
  expect(screen.getByAltText(T.overview)).toBeTruthy();
});
it("解码器只有 VP9 时直接播放 WebM，重新渲染沿用同一视频", async () => {
  probe.mockImplementation((type: string) => (type.includes("webm") ? "probably" : ""));
  const app = render(<LoginStage active />);
  await waitFor(() => expect(getMovie()?.src).toMatch(/\.webm/));
  const v = getMovie();
  fireEvent.loadedData(v);
  app.rerender(<LoginStage active={false} />);
  expect(getMovie()).toBe(v);
  app.rerender(<LoginStage active />);
  expect(getMovie()).toBe(v);
  expect(play).toHaveBeenCalledTimes(1);
});
it("晚到的播放拒绝不能打断替代片源", async () => {
  let reject!: (err: unknown) => void;
  play.mockReturnValueOnce(
    new Promise<void>((_, r) => {
      reject = r;
    }),
  );
  render(<LoginStage active />);
  await waitFor(() => expect(getMovie()).toBeTruthy());
  fireEvent.loadedData(getMovie());
  fireEvent.error(getMovie());
  fireEvent.loadedData(getMovie());
  await act(async () => reject(new DOMException("obsolete", "AbortError")));
  expect(button(T.pause)).toBeTruthy();
  expect(getMovie().src).toMatch(/\.webm/);
});

it("页面隐藏时暂停，回来时只恢复用户原本要求播放的动画", async () => {
  let hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  const visibility = (value: boolean) => {
    hidden = value;
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
  };
  render(<LoginStage active />);
  await waitFor(() => expect(getMovie()).toBeTruthy());
  fireEvent.loadedData(getMovie());
  visibility(true);
  expect(getMovie().pause).toHaveBeenCalled();
  visibility(false);
  expect(play).toHaveBeenCalledTimes(2);
  fireEvent.click(button(T.pause));
  visibility(true);
  visibility(false);
  expect(play).toHaveBeenCalledTimes(2);
  expect(button(T.play)).toBeTruthy();
});
