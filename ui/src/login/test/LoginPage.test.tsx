import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { backTo, LoginPage } from "../LoginPage";

const answers: Record<string, (body: Record<string, string>) => [number, unknown]> = {};
const calls: { url: string; body: Record<string, string> }[] = [];

function open(at = "/login") {
  calls.length = 0;
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const body = init?.body ? JSON.parse(String(init.body)) : {};
    calls.push({ url, body });
    const [status, value] = answers[url](body);
    return new Response(JSON.stringify(value), { status });
  });
  answers["/api/meta"] = () => [200, { site: "某客户", version: "1.0.0", passwordFile: "/opt/hiops/data/initial-password" }];
  const router = createMemoryRouter([{ path: "/login", element: <LoginPage /> }, { path: "*", element: <p>进来了</p> }], { initialEntries: [at] });
  render(<ConfigProvider button={{ autoInsertSpace: false }}><App><QueryClientProvider client={new QueryClient()}><RouterProvider router={router} /></QueryClientProvider></App></ConfigProvider>);
  return router;
}
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("登录后回到原来的页面", async () => {
  const router = open("/login?to=" + encodeURIComponent("/hosts?join=1"));
  expect(await screen.findByText("某客户")).toBeTruthy();
  answers["/api/login"] = () => [200, { username: "wang", mustChange: false }];
  type("用户名", "wang");
  type("密码", "secret");
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  await screen.findByText("进来了");
  expect(router.state.location.pathname + router.state.location.search).toBe("/hosts?join=1");
});

it("密码不对时说原因，不离开", async () => {
  open();
  answers["/api/login"] = () => [401, { error: "用户名或密码不对" }];
  type("用户名", "wang");
  type("密码", "secret");
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  expect(await screen.findByText("用户名或密码不对")).toBeTruthy();
});

it("第一次登录直接改密码，不用再输一遍初始密码，改完就进去", async () => {
  const router = open();
  expect(await screen.findByText("/opt/hiops/data/initial-password")).toBeTruthy();
  answers["/api/login"] = () => [200, { username: "admin", mustChange: true }];
  answers["/api/me/password"] = () => [200, {}];
  type("用户名", "admin");
  type("密码", "initial-1");
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  expect(await screen.findByRole("heading", { name: "设置新密码" })).toBeTruthy();
  const save = screen.getByRole("button", { name: "保存并进入" });
  type("新密码", "short");
  type("再输一遍", "short");
  fireEvent.click(save);
  expect(await screen.findByText("新密码不满足下面的规则")).toBeTruthy();
  type("新密码", "Longer-pass-1");
  type("再输一遍", "Longer-pass-1");
  fireEvent.click(save);
  await screen.findByText("进来了");
  expect(calls.at(-1)).toEqual({ url: "/api/me/password", body: { old: "initial-1", password: "Longer-pass-1" } });
  await waitFor(() => expect(router.state.location.pathname).toBe("/installs"));
});

it("只回到本站的地址", () => {
  expect(backTo("/hosts")).toBe("/hosts");
  for (const bad of [null, "", "//evil.example", "/\\evil.example", "https://evil.example", "/login?to=/x"]) expect(backTo(bad)).toBe("/installs");
});
