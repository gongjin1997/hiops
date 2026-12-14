import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { MemoryRouter } from "react-router";
import { msg } from "@/i18n";
import { LoginPage } from "../LoginPage";
import { StageStatic } from "../stage/LoginStage";

/** wide：是否按宽屏（≥ 1024）渲染。jsdom 没有 WebGL，宽屏时左侧显示静态分层图。 */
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

it("宽屏左侧有三幕说明；不支持 WebGL 时显示静态分层图，不创建画布", async () => {
  mount(true);
  const stage = await screen.findByRole("complementary", { name: msg.auth.stage.label });
  for (const step of msg.auth.stage.steps) expect(stage.textContent).toContain(step.title);
  expect(await screen.findByText(msg.auth.stage.products.hzero.name)).toBeTruthy();
  expect(document.querySelector("canvas")).toBeNull();
});

it("没有动画时的静态分层图列出用户场景、全部产品和 Hand Infra 基础服务，不画人物", () => {
  render(<StageStatic />);
  const T = msg.auth.stage;
  for (const name of Object.values(T.sites)) expect(screen.getByText(name)).toBeTruthy();
  for (const p of Object.values(T.products)) expect(screen.getByText(p.name)).toBeTruthy();
  for (const name of Object.values(T.infra)) expect(screen.getByText(name)).toBeTruthy();
  expect(screen.getByText(T.layers.infra)).toBeTruthy();
  const imgs = Array.from(document.querySelectorAll("img"));
  expect(imgs).toHaveLength(10);
  for (const img of imgs) expect(img.getAttribute("src")).toMatch(/^data:image\/svg\+xml/);
});
