import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";

const enabled = ["deploy.template:read"];
const root = "/api/v1/environments/";
const requests: string[] = [];
const row = (id: string, version: string, deployCount?: unknown, overrides = {}) => ({
  id,
  name: "模板" + id,
  version,
  deployCount,
  ...overrides,
});
const count = (name: string) => {
  const headers = screen.getAllByRole("columnheader");
  const i = headers.findIndex((h) => h.textContent === "部署次数");
  expect(i).toBeGreaterThan(0);
  return within(screen.getByText(name).closest("tr")!).getAllByRole("cell")[i].textContent;
};
function mount(list: (env: string) => Response | Promise<Response>, permissions = enabled) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, [
    { id: "a", appId: "app-a" },
    { id: "b", appId: "app-b" },
  ]);
  for (const id of ["a", "b"]) client.setQueryData(authKeys.navigation(id), { environmentId: id, permissions });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      requests.push(input);
      const url = new URL(input, "http://local");
      if (url.pathname.endsWith("/templates")) return list(url.pathname.split("/")[4]);
      return Response.json({ items: [] });
    }),
  );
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
  return { router, client };
}
beforeEach(() => {
  requests.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch).mock.calls.map(([, i]) => i?.method);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(methods.every((m) => m === "GET")).toBe(true);
  expect(requests.every((u) => /\/deploy\/(templates|run-groups)\?page=1&pageSize=20$/.test(u))).toBe(true);
});

it("只展示与当前行版本对应的值，重复绑定不在页面另算，历史计数不补缺", async () => {
  mount(() =>
    Response.json({
      items: [
        row("A", "v2", 5, { members: ["n", "n"], versions: [{ version: "v1", deployCount: 99 }] }),
        row("B", "v1", 0),
        row("C", "v3", undefined, { deployNum: 4, versions: [{ deployCount: 9 }] }),
        row("D", "v4", Number.MAX_SAFE_INTEGER),
      ],
    }),
  );
  await screen.findByText("模板A");
  expect(count("模板A")).toBe("5");
  expect(count("模板B")).toBe("0");
  expect(count("模板C")).toBe("未知");
  expect(count("模板D")).toBe("9,007,199,254,740,991");
  expect(requests.sort()).toEqual([root + "a/deploy/run-groups?page=1&pageSize=20", root + "a/deploy/templates?page=1&pageSize=20"]);
});

it("缺字段、非整数、越界、错误环境或非当前版不冒充零", async () => {
  const bad = [null, "0", true, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, {}, []];
  const values = [
    ...bad.map((v, i) => row(String(i), "v2", v)),
    row("blank", "", 2),
    row("otherEnv", "v2", 3, { envId: "b" }),
    row("past", "v2", 9, { current: false }),
    row("wrong", "v2", 7, { currentVersion: "v3" }),
  ];
  mount(() => Response.json({ items: values }));
  await screen.findByText(values[0].name);
  for (const value of values) expect(count(value.name)).toBe("未知");
});
it("刷新同一编号后读取对应新版，不保留历史值或按模板名合并", async () => {
  let version = 1;
  mount(() =>
    Response.json({ items: [row("A", "v" + version, version === 1 ? 15 : 0), row("B", "v1", 9, { name: "模板A" })] }),
  );
  await screen.findByText("15");
  version = 2;
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("v2");
  expect(screen.queryByText("15")).toBeNull();
  expect(screen.getByText("9")).toBeTruthy();
  expect(requests.filter((url) => url.includes("/templates?"))).toHaveLength(2);
});
it("切环境后同一模板编号的旧响应不能覆盖新次数", async () => {
  let finish!: (response: Response) => void;
  const deferred = new Promise<Response>((r) => (finish = r));
  const { router } = mount((env) => (env === "a" ? deferred : Response.json({ items: [row("A", "v2", 4)] })));
  await waitFor(() => expect(requests).toContain(root + "a/deploy/templates?page=1&pageSize=20"));
  await act(async () => {
    await router.navigate("/console/env/b/apps/templates");
  });
  await screen.findByText("模板A");
  expect(count("模板A")).toBe("4");
  await act(async () => {
    finish(Response.json({ items: [row("A", "v1", 77)] }));
    await deferred;
  });
  expect(count("模板A")).toBe("4");
  expect(screen.queryByText("v1")).toBeNull();
});
it("无读取权限不加载列表", async () => {
  mount(() => Response.json({ items: [] }), []);
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(requests).toHaveLength(0);
});
it("刷新拒绝后移除已显示的计数与导出入口", async () => {
  let denied = false;
  mount(() =>
    denied
      ? Response.json({ error: { message: "禁止读取" } }, { status: 403 })
      : Response.json({ items: [row("A", "v1", 7)] }),
  );
  await screen.findByText("模板A");
  denied = true;
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("没有权限查看");
  expect(screen.queryByText("模板A")).toBeNull();
  expect(screen.queryByText("导出")).toBeNull();
});
it("空列表沿用原空态", async () => {
  mount(() => Response.json({ items: [] }));
  await screen.findByText("还没有部署模板");
  expect(screen.queryByText("未知")).toBeNull();
});
it("计数读取冲突与空页分开", async () => {
  mount(() => Response.json({ error: { message: "未能读取次数", code: "CONFLICT" } }, { status: 409 }));
  await screen.findByText("未能读取次数");
  expect(screen.queryByText("还没有部署模板")).toBeNull();
});
