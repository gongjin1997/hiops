import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";

const read = "deploy.template:read";
const root = "/api/v1/environments/lab/deploy";
const template = {
  id: "t",
  name: "示例模板",
  version: "v2",
  revision: "r2",
  steps: [],
  parameters: [],
  readOnly: true,
};
const previous = { ...template, version: "v1", revision: "r1" };
const versions = {
  templateId: "t",
  currentVersion: "v2",
  revision: "r2",
  items: [
    { ...previous, current: false },
    { ...template, current: true },
  ],
};
const file = (row: unknown) => Response.json({ formatVersion: 2, template: row });
const path = root + "/templates/t";
const requests: URL[] = [];
const exportsSent = () => requests.filter((u) => u.pathname.endsWith("/export"));
type Reply = (url: URL) => Response | Promise<Response> | undefined;

function mount(reply?: Reply, permissions = [read]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, [
    { id: "lab", appId: "app1" },
    { id: "next", appId: "app2" },
  ]);
  for (const id of ["lab", "next"]) client.setQueryData(authKeys.navigation(id), { environmentId: id, permissions });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input, "http://localhost");
      requests.push(url);
      const response = reply?.(url);
      if (response) return response;
      if (url.pathname === path + "/versions") return Response.json(versions);
      if (url.pathname === path + "/export")
        return file(url.searchParams.get("version") === "v1" ? previous : template);
      if (url.pathname.endsWith("/templates")) return Response.json({ items: [template] });
      return Response.json({ items: [] });
    }),
  );
  const create = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:local");
  const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  const link = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/*", element: <Component /> }], {
    initialEntries: ["/console/env/lab/apps/templates"],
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
  return { client, link, create, revoke, router };
}
beforeEach(() => {
  requests.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch).mock.calls.map(([, opt]) => opt?.method);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(methods.every((m) => m === "GET")).toBe(true);
});
const open = async () => {
  fireEvent.click(await screen.findByRole("button", { name: "导出" }));
  return within(await screen.findByRole("dialog", { name: "导出模板" }));
};
const ready = async () => {
  const panel = await open();
  const ok = panel.getByRole<HTMLButtonElement>("button", { name: "导出" });
  await waitFor(() => expect(ok.disabled).toBe(false));
  return { ok, panel };
};

it.each(["v1", "v2"])("模板只读权限导出 %s 严格绑定版本及修订", async (version) => {
  const { link, create, revoke } = mount();
  const { ok, panel } = await ready();
  expect(panel.getAllByRole("radio")).toHaveLength(1);
  expect(panel.getByRole<HTMLInputElement>("radio", { name: "JSON 文件" }).checked).toBe(true);
  expect(exportsSent()).toEqual([]);
  if (version === "v1") {
    fireEvent.mouseDown(panel.getByRole("combobox", { name: "选择模板版本" }));
    fireEvent.click(await screen.findByTitle("v1"));
  }
  fireEvent.click(ok);
  await waitFor(() => expect(link).toHaveBeenCalledOnce());
  const choice = version === "v1" ? previous : template;
  expect(exportsSent().map((u) => [u.pathname, Object.fromEntries(u.searchParams)])).toEqual([
    [path + "/export", { version, revision: choice.revision }],
  ]);
  expect(link.mock.contexts[0]).toMatchObject({ download: "示例模板-" + version + ".json" });
  expect(create).toHaveBeenCalledOnce();
  expect(revoke).toHaveBeenCalledWith("blob:local");
});
it("取消选择不请求文件", async () => {
  const { link } = mount();
  const { panel } = await ready();
  fireEvent.click(panel.getByRole("button", { name: "取消" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(exportsSent()).toEqual([]);
  expect(link).not.toHaveBeenCalled();
});
it("无模板读取权限不显示列表入口，也不加载版本", async () => {
  mount(undefined, []);
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(screen.queryByText("导出")).toBeNull();
  expect(requests).toEqual([]);
});
it.each(["template", "version", "revision", "format"])("导出响应的 %s 不符时不下载", async (key) => {
  const row = { ...template, [key === "template" ? "id" : key]: "other" };
  const { link, create } = mount((u) =>
    u.pathname.endsWith("/export")
      ? Response.json({ formatVersion: key === "format" ? 1 : 2, template: row })
      : undefined,
  );
  const { ok } = await ready();
  fireEvent.click(ok);
  await screen.findByText(/返回的模板、版本/);
  expect(create).not.toHaveBeenCalled();
  expect(link).not.toHaveBeenCalled();
});
it.each(["cancel", "env", "revoke"])("并发点击只发一次，%s 后迟回无下载", async (reason) => {
  let finish!: (r: Response) => void;
  const delay = new Promise<Response>((resolve) => {
    finish = resolve;
  });
  const { router, client, link, create } = mount((u) => (u.pathname.endsWith("/export") ? delay : undefined));
  const { panel, ok } = await ready();
  act(() => {
    ok.click();
    ok.click();
  });
  await waitFor(() => expect(exportsSent()).toHaveLength(1));
  if (reason === "cancel") fireEvent.click(panel.getByRole("button", { name: "取消" }));
  if (reason === "env")
    await act(async () => {
      await router.navigate("/console/env/next/apps/templates");
    });
  if (reason === "revoke")
    act(() => {
      client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: [] });
    });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await act(async () => {
    finish(file(template));
    await delay;
  });
  expect(exportsSent()).toHaveLength(1);
  expect(create).not.toHaveBeenCalled();
  expect(link).not.toHaveBeenCalled();
});
it("缺失修订时不借列表行版本或修订", async () => {
  mount((u) =>
    u.pathname.endsWith("/versions")
      ? Response.json({ ...versions, revision: "", items: [{ ...template, revision: "", current: true }] })
      : undefined,
  );
  const panel = await open();
  await panel.findByRole("alert");
  expect(panel.getByRole<HTMLButtonElement>("button", { name: "导出" }).disabled).toBe(true);
  expect(exportsSent()).toEqual([]);
});

it("只解析导出身份，原文中的长整数、空格及末尾换行逐字节保留", async () => {
  const raw =
    '{"formatVersion":2, "template":{"name":"门户","id":"t","version":"v2","revision":"r2","steps":[{"stepId":9007199254740993,"nested":{"large":9223372036854775807}}]}}\n';
  const { create, link } = mount((u) => (u.pathname.endsWith("/export") ? new Response(raw) : undefined));
  const { ok } = await ready();
  fireEvent.click(ok);
  await waitFor(() => expect(link).toHaveBeenCalledOnce());
  const blob = create.mock.calls[0][0] as Blob;
  const bytes = await new Promise<ArrayBuffer>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result as ArrayBuffer);
    reader.onerror = () => reject(reader.error);
    reader.readAsArrayBuffer(blob);
  });
  expect(Array.from(new Uint8Array(bytes))).toEqual(Array.from(new TextEncoder().encode(raw)));
});
it("无法校验的 JSON 不创建文件", async () => {
  const { create } = mount((u) => (u.pathname.endsWith("/export") ? new Response('{"formatVersion":2,') : undefined));
  const { ok, panel } = await ready();
  fireEvent.click(ok);
  await panel.findByRole("alert");
  expect(create).not.toHaveBeenCalled();
});
