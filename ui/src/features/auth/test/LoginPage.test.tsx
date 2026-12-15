import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { MemoryRouter } from "react-router";
import { msg } from "@/i18n";
import { LoginPage } from "../LoginPage";
import { StageStatic } from "../stage/LoginStage";

/** wide：是否按宽屏（≥ 1024）渲染。jsdom 没有 WebGL 或视频解码器，宽屏最终显示同景海报。 */
function mount(wide = false) {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: wide && query.includes("min-width"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }));
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    const url = new URL(path, "http://localhost");
    if (url.pathname.endsWith("/bootstrap")) return Response.json({ user: null });
    if (url.pathname.endsWith("/sso/providers")) return Response.json({ enabled: false });
    return Response.json({}, { status: 404 });
  }));
  render(
    <ConfigProvider locale={zhCN} theme={{ token: { motion: false } }}>
      <App><QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/login"]}><LoginPage /></MemoryRouter>
      </QueryClientProvider></App>
    </ConfigProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("登录页只有标志和表单，不写“第一次登录”“忘记密码”之类的说明", async () => {
  mount();
  expect(await screen.findByLabelText("登录名")).toBeTruthy();
  expect(screen.getByLabelText("密码")).toBeTruthy();
  expect(screen.getByRole("heading", { name: msg.common.product })).toBeTruthy();
  expect(screen.queryByText(/第一次登录|临时密码|忘记密码/)).toBeNull();
});

it("窄屏（不到 1024）不渲染左侧动画，也不加载动画分块", async () => {
  mount();
  await screen.findByLabelText("登录名");
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(document.querySelector("canvas")).toBeNull();
});

it("宽屏没有 WebGL 和可解码视频时回退同景海报，右栏登录仍可操作", async () => {
  mount(true);
  const stage = await screen.findByRole("complementary", { name: msg.auth.stage.label });
  const poster = await screen.findByAltText(msg.auth.stage.overview);
  expect(stage.contains(poster)).toBe(true);
  expect(stage.querySelector("canvas,video,button")).toBeNull();
  expect(screen.getByLabelText("登录名")).toBeTruthy();
  expect(screen.getByRole("button", { name: /^登\s*录$/ })).toBeTruthy();
});

it("海报内容沿用差旅行程、人工审批和消息送达的说明，只有一张图", () => {
  render(<StageStatic />);
  const image=screen.getByRole("img");
  expect(image.getAttribute("src")).toMatch(/trip.*\.webp/);
  expect(image.getAttribute("alt")).toMatch(/云与数据中心.*汇联易.*审批人批准.*消息队列.*预订车票/);
});
