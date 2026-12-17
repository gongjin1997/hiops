// 接口详情的试调页签（docs/design/页面设计.md 7.10）：任何状态码都原样显示，带调用编号；没收到响应单独提示。
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";

vi.mock("@/components/Code/Code", () => ({
  CodeViewer: ({ value, language, ariaLabel }: { value: string; language: string; ariaLabel: string }) =>
    <pre aria-label={ariaLabel} data-language={language}>{value}</pre>,
}));

const rule = {
  id: "a1", name: "订单明细", revision: 3, method: "GET", path: "/orders", service: "orders", enabled: true,
  needAuthorize: false, isLimit: false, perMinute: 0, perHour: 0, perDay: 0, queryKeys: ["code"],
  createdAt: "2026-12-01T00:00:00Z", updatedAt: "2026-12-01T00:00:00Z",
};
const root = "/api/v1/environments/a/gateway";
const READ = ["gateway.rule:read", "gateway.call:read"];

type Handler = (url: URL, init: RequestInit) => Response | Promise<Response>;

function mount(path: string, handler: Handler, permissions = READ) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, [{ id: "a", name: "甲区" }]);
  client.setQueryData(authKeys.me, { user: { id: "operator" } });
  client.setQueryData(authKeys.navigation("a"), { environmentId: "a", permissions });
  const requests: URL[] = [];
  vi.stubGlobal("fetch", async (input: string, init: RequestInit = {}) => {
    const url = new URL(input, "http://localhost");
    requests.push(url);
    if (url.pathname === `${root}/rules/a1`) return Response.json({ rule });
    if (url.pathname === `${root}/rules`) return Response.json({ items: [rule], total: 1 });
    return handler(url, init);
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/api/*", element: <Component /> }],
    { initialEntries: ["/console/env/a/api/" + path] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
    <App><QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider></App>
  </ConfigProvider>);
  return { router, requests };
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

const send = async () => fireEvent.click(await screen.findByRole("button", { name: /发起测试/ }));
const body = () => screen.getByLabelText("响应内容（只读）");

it("试调 200：按参数发请求，显示状态码、耗时、调用编号链接和缩进后的 JSON 正文", async () => {
  const { requests } = mount("apis/a1/test", () => new Response('{"ok":true}', {
    status: 200, headers: { "Content-Type": "application/json", "X-HiOPS-Call-ID": "call-200" },
  }));
  fireEvent.change(await screen.findByPlaceholderText("取值"), { target: { value: "A-1" } });
  await send();
  const link = await screen.findByRole("link", { name: "call-200" });
  expect(link.getAttribute("href")).toBe("/console/env/a/api/calls/call-200");
  const invoked = requests.find(u => u.pathname === `${root}/invoke/a1`)!;
  expect(invoked.searchParams.get("code")).toBe("A-1");
  expect(screen.getByText("200")).toBeTruthy();
  expect(screen.getByText(/^\d+ ms$/)).toBeTruthy();
  expect(body().textContent).toBe('{\n  "ok": true\n}');
  expect(body().getAttribute("data-language")).toBe("json");
  expect(screen.queryByRole("alert")).toBeNull();
});

it("试调 422：平台拒绝也照样显示状态码和正文，写明没有调用记录", async () => {
  mount("apis/a1/test", () => Response.json(
    { error: { code: "VALIDATION_FAILED", message: "请求含未登记的查询参数" } }, { status: 422 }));
  await send();
  expect(await screen.findByText("422")).toBeTruthy();
  expect(screen.getByText("平台未转发，没有调用记录")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /call-/ })).toBeNull();
  expect(body().textContent).toContain('"code": "VALIDATION_FAILED"');
  expect(screen.queryByRole("alert")).toBeNull();
});

it("试调 502：上游的文本正文原样显示，调用编号可以点到调用记录", async () => {
  mount("apis/a1/test", () => new Response("upstream timeout", {
    status: 502, headers: { "Content-Type": "text/plain", "X-HiOPS-Call-ID": "call-502" },
  }));
  await send();
  expect(await screen.findByText("502")).toBeTruthy();
  expect(screen.getByRole("link", { name: "call-502" }).getAttribute("href")).toBe("/console/env/a/api/calls/call-502");
  expect(body().textContent).toBe("upstream timeout");
  expect(body().getAttribute("data-language")).toBe("text");
});

it("断网：写“没有收到完整的 HTTP 响应”，清掉上一次的结果", async () => {
  let online = true;
  mount("apis/a1/test", () => {
    if (online) return new Response(null, { status: 204, headers: { "X-HiOPS-Call-ID": "call-204" } });
    throw new TypeError("Failed to fetch");
  });
  await send();
  expect(await screen.findByText("204")).toBeTruthy();
  expect(screen.getByText("没有响应正文")).toBeTruthy();
  online = false;
  await send();
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("没有收到完整的 HTTP 响应");
  expect(alert.textContent).toContain("网络连接失败");
  expect(screen.queryByText("204")).toBeNull();
  expect(screen.queryByText("响应结果")).toBeNull();
});

it("没有调用记录的查看权限时，调用编号只显示不链接", async () => {
  mount("apis/a1/test", () => Response.json({ ok: true }, { headers: { "X-HiOPS-Call-ID": "call-201" } }),
    ["gateway.rule:read"]);
  await send();
  expect(await screen.findByText("call-201")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "call-201" })).toBeNull();
});
