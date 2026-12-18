import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../../routes";
import { ConfirmProvider } from "@/foundation";

const read = "deploy.template:read";
const scope = "environment";
const hint = "限本环境有模板读取权限的用户";
const row = (id: string, visibilityScope?: unknown, extra = {}) => ({
  id,
  name: "模板" + id,
  version: "v2",
  revision: "r2",
  deployCount: 5,
  updatedByName: "张三",
  visibilityScope,
  ...extra,
});
const calls: string[] = [];
const list = (env: string) => "/api/v1/environments/" + env + "/deploy/templates?page=1&pageSize=20";

function mount(source: (env: string) => Response | Promise<Response>, permissions = [read]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "me" } });
  client.setQueryData(envKeys.list, [
    { id: "a", appId: "one" },
    { id: "b", appId: "two" },
  ]);
  for (const id of ["a", "b"]) client.setQueryData(authKeys.navigation(id), { environmentId: id, permissions });
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    calls.push(input);
    return input.endsWith("/run-groups?page=1&pageSize=20") ? Response.json({ items: [] }) : source(input.split("/")[4]);
  }));
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/*", element: <Component /> }], {
    initialEntries: ["/console/env/a/apps/templates"],
  });
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
  return { client, router };
}

function cell(id: string, title = "可见范围") {
  const index = screen.getAllByRole("columnheader").findIndex((th) => th.textContent === title);
  expect(index).toBeGreaterThan(0);
  return within(screen.getByText("模板" + id).closest("tr")!).getAllByRole("cell")[index];
}

beforeEach(() => {
  calls.length = 0;
  // 这一列默认收起（1280 宽放不下全部列），测的是用户在列设置里打开它之后的内容
  localStorage.setItem("hiops.pref.table.apps.templates", JSON.stringify({ columns: { visibilityScope: true, updatedByName: true } }));
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch).mock.calls.map(([, init]) => init?.method);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(methods.every((m) => m === "GET")).toBe(true);
  expect(calls.every((u) => /\/deploy\/(templates|run-groups)\?page=1&pageSize=20$/.test(u))).toBe(true);
});

it("只显示当前行明确返回的本环境范围，保留来源、次数和更新人", async () => {
  const items = [
    row("甲", scope, { share: "N", createdBy: "other", readOnly: true, sourceVersionId: "source" }),
    row("乙", scope, { share: "Y", createdBy: "me", deployCount: 0 }),
    row("丙", scope, { envId: "a", appId: "one" }),
  ];
  mount(() => Response.json({ items }));
  await screen.findByText("模板甲");
  for (const r of items) {
    expect(cell(r.id).textContent).toBe("本环境");
    expect(within(cell(r.id)).getByTitle(hint)).toBeTruthy();
    expect(cell(r.id).querySelector("svg,button,a")).toBeNull();
  }
  expect(cell("甲", "当前版本").nextElementSibling).toBe(cell("甲"));
  expect(cell("甲", "来源").textContent).toBe("产品版本只读");
  expect(cell("乙", "来源").textContent).toBe("环境本地");
  expect(cell("甲", "部署次数").textContent).toBe("5");
  expect(cell("乙", "部署次数").textContent).toBe("0");
  expect(cell("乙", "最后更新人").textContent).toBe("张三");
});

it("旧标志、来源、只读、创建人、历史或父项均不决定可见范围", async () => {
  const items = [
    row("旧甲", undefined, { share: "Y", createdBy: "me", readOnly: true }),
    row("旧乙", undefined, { share: "N", createdBy: "other", sourceVersionId: "source" }),
    row("旧丙", undefined, { parent: { visibilityScope: scope }, versions: [{ visibilityScope: scope }] }),
  ];
  mount(() => Response.json({ items }));
  await screen.findByText("模板旧甲");
  for (const r of items) expect(cell(r.id).textContent).toBe("未知");
  expect(document.body.textContent).not.toMatch(/公开|私有|本环境/);
});

it("未知枚举、类型异常和环境、应用或版本矛盾均保留未知", async () => {
  const bad = [null, true, 1, {}, [scope], "", " ", "Environment", "environment ", "public", "private", "Y", "N"];
  const items = [
    ...bad.map((v, i) => row(String(i), v)),
    row("异环境", scope, { envId: "b" }),
    row("异应用", scope, { appId: "two" }),
    row("历史", scope, { current: false }),
    row("冲突", scope, { currentVersion: "v1" }),
  ];
  mount(() => Response.json({ items }));
  await screen.findByText("模板0");
  for (const r of items) expect(cell(r.id).textContent).toBe("未知");
  expect(screen.queryByTitle(hint)).toBeNull();
});

it("刷新同一编号时立即采用新回复，缺失不沿用，拒绝后移除列表", async () => {
  let response = () => Response.json({ items: [row("甲", scope)] });
  mount(() => response());
  await screen.findByText("本环境");
  response = () => Response.json({ items: [row("甲", undefined, { version: "v3", share: "Y" })] });
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("v3");
  expect(cell("甲").textContent).toBe("未知");
  response = () => Response.json({ error: { message: "读取被拒绝" } }, { status: 403 });
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("没有权限查看");
  expect(screen.queryByText("模板甲")).toBeNull();
});

it("环境切换后同编号迟回不会改变新范围，撤权后清空", async () => {
  let finish!: (response: Response) => void;
  const delayed = new Promise<Response>((resolve) => (finish = resolve));
  const { client, router } = mount((env) => env === "a" ? delayed : Response.json({ items: [row("甲")] }));
  await waitFor(() => expect(calls).toContain(list("a")));
  await act(async () => {
    await router.navigate("/console/env/b/apps/templates");
  });
  await screen.findByText("模板甲");
  expect(cell("甲").textContent).toBe("未知");
  await act(async () => {
    finish(Response.json({ items: [row("甲", scope)] }));
    await delayed;
  });
  expect(cell("甲").textContent).toBe("未知");
  act(() => {
    client.setQueryData(authKeys.navigation("b"), { environmentId: "b", permissions: [] });
  });
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(screen.queryByText("模板甲")).toBeNull();
});

it("无权不取列表", async () => {
  mount(() => Response.json({ items: [row("甲", scope)] }), []);
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(calls).toEqual([]);
});

it("200 行各自取值，仅请求模板和运行组原列表各一次", async () => {
  const items = Array.from({ length: 200 }, (_, i) => row(String(i), i % 2 ? scope : undefined));
  mount(() => Response.json({ items }));
  await screen.findByText("模板199", {}, { timeout: 5000 });
  expect(screen.getAllByText("本环境")).toHaveLength(100);
  expect(cell("198").textContent).toBe("未知");
  expect(cell("199").textContent).toBe("本环境");
  expect(calls.sort()).toEqual([list("a")]);
});
