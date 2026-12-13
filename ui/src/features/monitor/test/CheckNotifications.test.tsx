import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { ChecksPage } from "../pages/ChecksPage";

const option = { id: "duty", name: "值班组", kind: "webhook", available: true, enabled: true };
const initial = { revision: 0, events: [], channelIds: [] };
const root = "/api/v1/environments/";
const path = root + "a/checks/rule%2F1/notification-binding";
const options = root + "a/notification-options?purpose=alert";
const denied = () => Response.json({ error: { message: "sensitive-marker" } }, { status: 403 });

function mount(respond: (url: string, init: RequestInit) => Response | Promise<Response>, writable = true) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(envKeys.list, [{ id: "a" }, { id: "b" }]);
  for (const env of ["a", "b"]) {
    client.setQueryData(authKeys.navigation(env), { permissions: ["observe.metric:read", ...(writable ? ["observe.check:write"] : [])] });
  }
  const requests = vi.fn(async (url: string, init: RequestInit) => {
    if (url.endsWith("/checks")) return Response.json({ items: [{
      id: "rule/1", name: url === root + "a/checks" ? "甲检查" : "乙检查", checkType: "process", config: {},
    }] });
    return respond(url, init);
  });
  vi.stubGlobal("fetch", requests);
  const router = createMemoryRouter([{ path: "/:env", element: <ChecksPage /> }], { initialEntries: ["/a"] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider>
  </App></ConfigProvider>);
  return { router, requests, writes: () => requests.mock.calls.filter(([, init]) => init.method === "PUT") };
}

async function open() {
  fireEvent.click(await screen.findByText("更多"));
  fireEvent.click(await screen.findByText("通知设置"));
  return within(await screen.findByRole("dialog"));
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("停用、不支持的方式和不可用候选都不显示，候选失败可重试，拒绝不暴露详情", async () => {
  let calls = 0;
  const { requests, writes } = mount(() => {
    calls++;
    if (calls === 1) return new Response(null, { status: 503 });
    if (calls === 2) return denied();
    return Response.json({ items: [{ ...option, enabled: false }, { ...option, available: false }, { ...option, kind: "smtp" }] });
  });
  fireEvent.click(await screen.findByText("重试"));
  await screen.findByText(/没有权限查看/);
  expect(screen.queryByText("sensitive-marker")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: /刷新/ }));
  await waitFor(() => expect(calls).toBe(3));
  await waitFor(() => expect(screen.queryByText(/没有权限查看/)).toBeNull());
  fireEvent.click(screen.getByText("更多"));
  await screen.findByText("编辑");
  expect(screen.queryByText("通知设置")).toBeNull();
  expect(requests.mock.calls.filter(([url]) => url === options)).toHaveLength(3);
  expect(writes()).toHaveLength(0);
});

it("仅显示告警事件，首次为绑定版本 0，重复点击只写一次，回读失败只重试读取", async () => {
  const receipt = { revision: 1, channelIds: ["duty"], events: ["triggered"] };
  let reads = 0;
  const { writes } = mount((url, init) => {
    if (url === options) return Response.json({ items: [option] });
    if (url !== path) throw new Error(url);
    if (init.method === "PUT") return Response.json(receipt);
    reads++;
    return reads === 1 ? Response.json(initial) : reads === 2 ? new Response(null, { status: 503 }) : Response.json(receipt);
  });
  const dialog = await open();
  const select = await dialog.findByRole("combobox");
  expect(dialog.queryByText("执行失败")).toBeNull();
  fireEvent.click(dialog.getByText("告警触发"));
  fireEvent.click(dialog.getByText("保存"));
  await dialog.findByText("请选择通知渠道");
  expect(writes()).toHaveLength(0);
  fireEvent.mouseDown(select);
  fireEvent.click((await screen.findAllByText("值班组")).at(-1)!);
  const button = dialog.getByText("保存");
  act(() => { fireEvent.click(button); fireEvent.click(button); });
  await dialog.findByText(/已收到保存回执/);
  expect(dialog.queryByText("通知设置已保存")).toBeNull();
  fireEvent.click(dialog.getByText("重试"));
  await dialog.findByText("通知设置已保存");
  expect(reads).toBe(3);
  expect(writes()).toHaveLength(1);
  const [url, init] = writes()[0];
  expect(url).toBe(path);
  expect(JSON.parse(String(init.body))).toEqual({ ...receipt, revision: 0 });
  expect(new Headers(init.headers).get("Idempotency-Key")).toBeTruthy();
});

it("停用引用仅以失效标签呈现，明确解除提交双空数组并递增", async () => {
  const stale = { revision: 4, events: ["recovered"], channelIds: ["old-marker"] };
  const { writes } = mount((url) => url === options ? Response.json({ items: [option] })
    : Response.json(writes().length ? { ...initial, revision: 5 } : stale));
  const dialog = await open();
  await dialog.findAllByText("已失效渠道");
  expect(dialog.queryByText("old-marker")).toBeNull();
  fireEvent.click(dialog.getByText("保存"));
  expect(writes()).toHaveLength(0);
  fireEvent.click(dialog.getByText("解除绑定"));
  expect(writes()).toHaveLength(0);
  fireEvent.click(dialog.getByText("确认解除绑定"));
  await dialog.findByText("已解除通知绑定");
  expect(JSON.parse(String(writes()[0][1].body))).toEqual({ ...initial, revision: 4 });
});

it("环境切换后延迟返回的绑定不能打开另一环境的同名对象", async () => {
  let resolve!: (response: Response) => void;
  const late = new Promise<Response>((done) => { resolve = done; });
  const { router, writes } = mount((url) => url === path ? late : Response.json({ items: url === options ? [option] : [] }), false);
  fireEvent.click(await screen.findByText("通知设置"));
  await screen.findByRole("dialog");
  await act(() => router.navigate("/b"));
  await screen.findByText("乙检查");
  await act(async () => resolve(Response.json({ revision: 1, events: ["triggered"], channelIds: ["duty"] })));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByText("甲检查")).toBeNull();
  expect(screen.queryByText("通知设置")).toBeNull();
  expect(writes()).toHaveLength(0);
});
