import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { Component } from "../../routes";

const read = "deploy.template:read";
const execute = "deploy.stack:execute";
const route = "/console/env/a/apps/stacks/new";
const list = "/api/v1/environments/a/deploy/templates";
const target = list + "/t-1/versions";
const selected = "?templateId=t-1&templateVersion=v1";
const row = (i: number, version = i === 1 ? "Build.Tail" : "v2") => ({
  id: "t-" + i, name: i === 1 ? "End %_Note" : "模板" + i,
  version, revision: "rev-" + i + "-" + version, updatedAt: "2026-04-01T10:15:00Z",
  parameters: [{ key: "field", type: "string", label: "目标值", defaultValue: "继承" + version }],
  steps: [{ key: "start", name: "准备步骤" + version, type: "startStep" }],
});
const rows = Array.from({ length: 221 }, (_, i) => row(221 - i));
const requests: URL[] = [];
const writes: Record<string, unknown>[] = [];
const json = (data: unknown) => Response.json(data);

function reply(u: URL) {
  if (u.pathname.endsWith("/step-types")) return json({ items: [] });
  if (u.pathname === list) {
    const page = Number(u.searchParams.get("page"));
    const pageSize = Number(u.searchParams.get("pageSize"));
    const q = u.searchParams.get("q")?.toLowerCase() ?? "";
    const matching = rows.filter(r => r.name.toLowerCase().includes(q) || r.version.toLowerCase().includes(q));
    return json({ page, pageSize, total: matching.length, tabTotal: rows.length,
      items: matching.slice((page - 1) * pageSize, page * pageSize) });
  }
  const m = u.pathname.match(/templates\/t-(\d+)\/versions(?:\/(.+))?$/);
  if (!m) return Response.json({}, { status: 404 });
  const n = Number(m[1]);
  if (m[2]) return json(row(n, m[2]));
  const current = row(n);
  return json({ templateId: current.id, currentVersion: current.version, revision: current.revision,
    items: [{ ...current, current: true }, { ...row(n, "v1"), current: false }] });
}

type Intercept = (url: URL) => Response | Promise<Response> | undefined;
function mount(search = "", handler?: Intercept, permissions = [read, execute]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, [{ id: "a", appId: "one", class: "test" }, { id: "b", appId: "two" }]);
  client.setQueryData(authKeys.navigation("a"), { environmentId: "a", permissions });
  client.setQueryData(authKeys.navigation("b"), { environmentId: "b", permissions: [] });
  vi.stubGlobal("fetch", vi.fn(async (input: string, init: RequestInit) => {
    const url = new URL(input, "http://local");
    requests.push(url);
    if (init.method !== "GET") {
      if (init.method !== "POST" || url.pathname !== "/api/v1/environments/a/deploy/stacks") throw new Error("unexpected request");
      writes.push(JSON.parse(String(init.body)));
      return Response.json({ id: "memory" }, { status: 202 });
    }
    return handler?.(url) ?? reply(url);
  }));
  const router = createMemoryRouter([
    { path: "/console/env/:env/apps/*", element: <Component /> },
    { path: "/console/env/a/apps/stacks/memory", element: <span>内存回执</span> },
  ], { initialEntries: [route + search] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider>
  </App></ConfigProvider>);
  return { client, router };
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>("button", { name });
const open = async (replace = false) => {
  fireEvent.click(button(replace ? "更换部署模板" : "选择模板"));
  return within(await screen.findByRole("dialog"));
};
const search = (q: string) => {
  const input = screen.getByPlaceholderText("搜索模板名称或当前版本");
  fireEvent.change(input, { target: { value: q } });
  fireEvent.keyDown(input, { key: "Enter", keyCode: 13 });
};
const choose = async (name: string) => {
  const cell = await screen.findByText(name);
  fireEvent.click(within(cell.closest("tr")!).getByRole("button"));
};
const scrollTo = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollTo");
beforeEach(() => {
  requests.length = writes.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
  Object.defineProperty(HTMLElement.prototype, "scrollTo", { value: vi.fn(), configurable: true });
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  if (scrollTo) Object.defineProperty(HTMLElement.prototype, "scrollTo", scrollTo);
  else Reflect.deleteProperty(HTMLElement.prototype, "scrollTo");
});

it("打开才读列表，第 12 页选择末项历史版，确认后卡片、参数和内存提交一致", async () => {
  const { router } = mount();
  expect(requests.some(r => r.pathname === list)).toBe(false);
  const drawer = await open();
  fireEvent.click(await drawer.findByText("12", { selector: "a" }));
  await choose("End %_Note");
  await drawer.findByText("已核对版本与修订");
  fireEvent.mouseDown(drawer.getByRole("combobox", { name: "部署版本" }));
  fireEvent.click(await screen.findByText("v1", { selector: "div[title] > div" }));
  await waitFor(() => expect(requests.some(u => u.pathname === target + "/v1" &&
    u.searchParams.get("revision") === "rev-1-v1")).toBe(true));
  await waitFor(() => expect(button("确认选择").disabled).toBe(false));
  expect(router.state.location.search).toBe("");
  fireEvent.click(button("确认选择"));
  await screen.findByDisplayValue("继承v1");
  expect(router.state.location.search).toBe(selected);
  expect(screen.getByText("准备步骤v1")).toBeTruthy();
  expect(screen.getByRole("link", { name: "编辑模板" }).getAttribute("href")).toContain("/t-1/versions/v1");
  fireEvent.click(button("开始部署"));
  fireEvent.click(button("开始部署"));
  await screen.findByText("内存回执");
  expect(writes).toHaveLength(1);
  expect(writes[0]).toMatchObject({ templateId: "t-1", templateVersion: "v1", parameters: {} });
  expect(writes[0]).not.toHaveProperty("templateRevision");
});

it.each(["End %_Note", "bUiLd.TaIl"])("搜索 %s 只走分页，取消不改深链与手动覆盖", async q => {
  const { router } = mount("?templateId=t-2&templateVersion=v1");
  fireEvent.change(await screen.findByDisplayValue("继承v1"), { target: { value: "保留" } });
  const drawer = await open(true);
  search("  " + q + "  ");
  await drawer.findByText("共 1 条");
  await choose("End %_Note");
  await drawer.findByText("已核对版本与修订");
  expect(requests.filter(r => r.pathname === list).at(-1)?.searchParams.get("q")).toBe(q);
  fireEvent.click(drawer.getByRole("button", { name: "取消" }));
  expect(screen.getByDisplayValue("保留")).toBeTruthy();
  expect(router.state.location.search).toBe("?templateId=t-2&templateVersion=v1");
  expect(writes).toEqual([]);
});

it("同编号从默认选版进入 chooseVersion 不沿用先前当前版", async () => {
  const { router } = mount("?templateId=t-1");
  await screen.findByDisplayValue("继承Build.Tail");
  await act(async () => { await router.navigate(route + "?templateId=t-1&chooseVersion=1"); });
  await screen.findByText(/此堆栈未记录模板版本/);
  expect(button("开始部署").disabled).toBe(true);
  expect(screen.queryByDisplayValue("继承Build.Tail")).toBeNull();
  expect(requests.some(r => r.pathname === list)).toBe(false);
});

it("旧端只保留返回范围，不冒充全量", async () => {
  mount("", u => u.pathname === list ? json({ items: [row(2)] }) : undefined);
  const drawer = await open();
  await drawer.findByText(/总数未知/);
  expect(drawer.queryByText(/^共 .* 条$/)).toBeNull();
  search("Build.Tail");
  await drawer.findByText("未找到匹配的模板");
  expect(button("确认选择").disabled).toBe(true);
});

it.each([{ envId: "b" }, { appId: "two" }, { environmentId: "b" }])("错属候选 %j 无法选择", async extra => {
  mount("", u => u.pathname === list ? json({ items: [{ ...row(1), ...extra }] }) : undefined);
  const drawer = await open();
  await drawer.findByText("无法核对模板，请刷新后重试。");
  expect(button("确认选择").disabled).toBe(true);
  expect(requests.some(u => u.pathname === target)).toBe(false);
});

it.each([{ id: "t-2" }, { version: "other" }, { revision: "other" }, { envId: "b" }])("详情冲突 %j 不能确认", async bad => {
  mount("", u => u.searchParams.has("revision") ? json({ ...row(1), ...bad }) : undefined);
  const drawer = await open();
  search("Build.Tail");
  await choose("End %_Note");
  await drawer.findByText("模板版本或修订已变化，请刷新后重新选择。");
  expect(button("确认选择").disabled).toBe(true);
  expect(writes).toEqual([]);
});

it("二次确认期间目标修订变化，原参数和路由保留", async () => {
  let changed = false;
  const { router } = mount("?templateId=t-2&templateVersion=v1", u =>
    changed && u.pathname === target + "/Build.Tail" ? json({ ...row(1), revision: "changed" }) : undefined);
  fireEvent.change(await screen.findByDisplayValue("继承v1"), { target: { value: "保留" } });
  const drawer = await open(true);
  search("Build.Tail");
  await choose("End %_Note");
  await drawer.findByText("已核对版本与修订");
  fireEvent.click(button("确认选择"));
  changed = true;
  await screen.findByText("切换模板将清除当前手动覆盖的参数。");
  fireEvent.click(button("更换模板"));
  await screen.findByText("模板版本或修订已变化，请刷新后重新选择。");
  expect(screen.getByDisplayValue("保留")).toBeTruthy();
  expect(router.state.location.search).toBe("?templateId=t-2&templateVersion=v1");
  expect(writes).toEqual([]);
});

it("提交前修订变化阻断创建", async () => {
  let changed = false;
  mount(selected, u => changed && u.pathname === target + "/v1" ?
    json({ ...row(1, "v1"), revision: "other" }) : undefined);
  await screen.findByDisplayValue("继承v1");
  changed = true;
  fireEvent.click(button("开始部署"));
  await screen.findByText("该版本已更新，请刷新参数并核对后再部署。");
  expect(button("开始部署").disabled).toBe(true);
  expect(writes).toEqual([]);
});

it("撤销执行权后提交复核迟回不会继续创建", async () => {
  let held = false;
  let finish!: (value: Response) => void;
  const pending = new Promise<Response>(resolve => (finish = resolve));
  const { client } = mount(selected, u => held && u.pathname === target + "/v1" ? pending : undefined);
  await screen.findByDisplayValue("继承v1");
  held = true;
  fireEvent.click(button("开始部署"));
  await waitFor(() => expect(requests.filter(u => u.pathname === target + "/v1")).toHaveLength(2));
  await act(async () => {
    client.setQueryData(authKeys.navigation("a"), { environmentId: "a", permissions: [read] });
  });
  await screen.findByRole("button", { name: "回到运维总览" });
  await act(async () => { finish(json(row(1, "v1"))); await pending; });
  expect(writes).toEqual([]);
});

it("缺模板读权时不能取候选、版本或详情", async () => {
  mount(selected, undefined, [execute]);
  await screen.findByText("需要模板读取权限才能选择版本。");
  expect(requests).toEqual([]);
});
