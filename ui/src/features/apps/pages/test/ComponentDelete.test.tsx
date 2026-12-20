// 删除组件（页面设计 7.4，决策 D61）：删除收在“更多”里；确认框写明已插入模板不受影响、组件记录保留；
// 请求带列表读到的修订，失败原因留在确认框里，成功后提示并离开列表；只读成员和只读组件没有删除。
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { Component } from "../../routes";

const C = msg.apps.components;
const component = (id: string, name: string, code: string, revision: number, readOnly = false) => ({
  id, name, code, revision, readOnly, stepCount: 2, category: "local", disabled: false, insertable: true, steps: [],
  updatedBy: "tester", updatedAt: "2026-12-01T00:00:00Z",
});

function mount(opts: { write?: boolean; refuse?: { value: string } } = {}) {
  let items = [component("c1", "停止服务", "stop-svc", 3), component("c2", "检查端口", "check-port", 1), component("c3", "旧组件", "old", 1, true)];
  const deletes: string[] = [];
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  qc.setQueryData(authKeys.me, { user: { id: "tester", subjectType: "user" } });
  qc.setQueryData(envKeys.list, [{ id: "e", appId: "svc", name: "测试区", class: "staging" }]);
  qc.setQueryData(authKeys.navigation("e"), { environmentId: "e",
    permissions: opts.write === false ? ["deploy.template:read", "deploy.component:read"] : ["deploy.template:read", "deploy.component:read", "deploy.component:write"] });
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const url = new URL(input, "http://localhost");
    const path = url.pathname.replace("/api/v1/environments/e/deploy", "");
    if (init?.method === "DELETE") {
      deletes.push(path + url.search);
      if (opts.refuse?.value) return Response.json({ error: { message: opts.refuse.value } }, { status: 409 });
      items = items.filter(c => path !== `/components/${c.id}`);
      return Response.json({ deleted: true });
    }
    if (path === "/components") return Response.json({ total: items.length, items });
    return Response.json({ items: [], total: 0 });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/*", element: <Component /> }],
    { initialEntries: ["/console/env/e/apps/components"] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={qc}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider>
  </App></ConfigProvider>);
  return deletes;
}

const rowOf = async (name: string) => within((await screen.findByRole("button", { name })).closest("tr")!);
const listed = (name: string) => screen.queryByRole("button", { name }) !== null;

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("删除收在更多里：确认框写明记录保留，带修订删除；失败原因留在确认框，成功后提示并离开列表", async () => {
  const refuse = { value: "组件已被其他人修改，请刷新后重试" };
  const deletes = mount({ refuse });
  const row = await rowOf("停止服务");
  expect(row.queryByRole("button", { name: C.remove })).toBeNull();
  fireEvent.click(row.getByRole("button", { name: new RegExp(msg.common.more) }));
  fireEvent.click(await screen.findByRole("menuitem", { name: C.remove }));
  const ask = within(await screen.findByRole("dialog"));
  expect(ask.getByText(C.removeTitle("停止服务"))).toBeTruthy();
  expect(ask.getByText(C.removeBody)).toBeTruthy();
  expect(C.removeBody).toContain("组件记录保留");
  fireEvent.click(ask.getByRole("button", { name: C.remove }));
  expect(await ask.findByText(refuse.value)).toBeTruthy();
  expect(listed("停止服务")).toBe(true);

  refuse.value = "";
  fireEvent.click(ask.getByRole("button", { name: C.remove }));
  expect(await screen.findByText(C.removed)).toBeTruthy();
  await waitFor(() => expect(listed("停止服务")).toBe(false));
  expect(listed("检查端口")).toBe(true);
  expect(deletes).toEqual(["/components/c1?revision=3", "/components/c1?revision=3"]);
});

it("只读成员和只读组件都没有删除", async () => {
  mount();
  const old = await rowOf("旧组件");
  expect(old.getByRole("button", { name: msg.common.export })).toBeTruthy();
  expect(old.queryByRole("button", { name: new RegExp(msg.common.more) })).toBeNull();
  expect(old.queryByRole("button", { name: C.remove })).toBeNull();
  cleanup();
  mount({ write: false });
  const row = await rowOf("停止服务");
  expect(row.queryByRole("button", { name: C.remove })).toBeNull();
  expect(row.queryByRole("button", { name: new RegExp(msg.common.more) })).toBeNull();
});
