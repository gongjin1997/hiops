import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { unzipSync } from "three/addons/libs/fflate.module.js";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";
import { entryName, exportable, readExport } from "../batchExport/templateArchive";

const env = "lab";
const read = "deploy.template:read";
const data = (id: string, revision: string) => ({
  id,
  revision,
  name: "同名",
  version: "v1",
  steps: [],
  parameters: [],
  readOnly: true,
});
const items = [data("a", "r1"), data("b+", "r2"), data("c", "r3"), data("d", "")];
const requestPath = (id: string) => "/api/v1/environments/lab/deploy/templates/" + encodeURIComponent(id) + "/export";
const raw = (i: number) =>
  JSON.stringify({ formatVersion: 2, template: { ...items[i], steps: [{ stepId: 12345 }] } }).replace(
    "12345",
    "9007199254740993",
  ) + "\n";
const fail = (status: number) => Response.json({ error: { message: "读取失败" } }, { status });
const requests: URL[] = [];
const exportsSent = () => requests.filter((u) => u.pathname.endsWith("/export"));
const archiveData = async (blob: Blob) => {
  const buf = await new Promise<ArrayBuffer>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result as ArrayBuffer);
    reader.onerror = () => reject(reader.error);
    reader.readAsArrayBuffer(blob);
  });
  return unzipSync(new Uint8Array(buf));
};
function mount(reply?: (i: number) => Response | Promise<Response> | undefined, permissions = [read]) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(envKeys.list, [
    { id: env, appId: "app" },
    { id: "other", appId: "app2" },
  ]);
  for (const id of [env, "other"]) client.setQueryData(authKeys.navigation(id), { environmentId: id, permissions });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input, "http://localhost");
      requests.push(url);
      if (url.pathname.endsWith("/templates")) return Response.json({ items });
      if (url.pathname.endsWith("/run-groups")) return Response.json({ items: [] });
      const idx = items.findIndex((row) => requestPath(row.id) === url.pathname);
      if (idx < 0) return fail(404);
      return reply?.(idx) ?? new Response(raw(idx));
    }),
  );
  const create = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:zip");
  const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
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
  return { click, create, revoke, client, router };
}
beforeEach(() => {
  requests.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch)?.mock?.calls.map(([, opts]) => opts?.method) ?? [];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  expect(methods.every((m) => m === "GET")).toBe(true);
});
const button = (name: string) => screen.getByRole<HTMLButtonElement>("button", { name });
const choose = async (n = 2) => {
  const rows = await screen.findAllByRole("row", { name: /同名/ });
  for (const row of rows.slice(0, n)) fireEvent.click(within(row).getByRole("checkbox"));
  fireEvent.click(button("批量导出"));
  return within(await screen.findByRole("dialog"));
};

it("至少选两项，缺修订禁选，取消不取文件，保留原单版入口", async () => {
  mount();
  const rows = await screen.findAllByRole("row", { name: /同名/ });
  expect(within(rows[0]).getByRole("button", { name: "导出" })).toBeTruthy();
  expect(within(rows[3]).getByRole<HTMLInputElement>("checkbox").disabled).toBe(true);
  fireEvent.click(within(rows[0]).getByRole("checkbox"));
  expect(button("批量导出").disabled).toBe(true);
  fireEvent.click(within(rows[1]).getByRole("checkbox"));
  fireEvent.click(button("批量导出"));
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByText("r1")).toBeTruthy();
  expect(dialog.getByText("r2")).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "取消" }));
  expect(exportsSent()).toEqual([]);
  expect(screen.queryByText("批量删除")).toBeNull();
});
it("同名同版本各自传入修订，连点一次下载且 ZIP 解包与服务端字节一致", async () => {
  const { click, create, revoke } = mount();
  const ok = (await choose()).getByRole("button", { name: "导出 ZIP" });
  act(() => {
    ok.click();
    ok.click();
  });
  await waitFor(() => expect(click).toHaveBeenCalledOnce());
  expect(exportsSent().map((u) => [u.pathname, u.searchParams.get("version"), u.searchParams.get("revision")])).toEqual(
    [
      [requestPath("a"), "v1", "r1"],
      [requestPath("b+"), "v1", "r2"],
    ],
  );
  expect(requests.some((u) => u.pathname.endsWith("/versions"))).toBe(false);
  const entries = await archiveData(create.mock.calls[0][0] as Blob);
  expect(Object.keys(entries)).toEqual(["001-同名-v1.json", "002-同名-v1.json"]);
  Object.values(entries).forEach((bytes, i) => expect(new TextDecoder().decode(bytes)).toBe(raw(i)));
  expect(revoke).toHaveBeenCalledOnce();
});
it("仅收录核对过的项，旧修订 404 不回退，后续模板仍可导出", async () => {
  const { create } = mount((i) => (i === 1 ? fail(404) : undefined));
  const dialog = await choose(3);
  fireEvent.click(dialog.getByRole("button", { name: "导出 ZIP" }));
  await dialog.findByText("版本或修订已失效");
  await waitFor(() => expect(create).toHaveBeenCalledOnce());
  expect(Object.keys(await archiveData(create.mock.calls[0][0] as Blob))).toEqual([
    "001-同名-v1.json",
    "003-同名-v1.json",
  ]);
  expect(exportsSent()).toHaveLength(3);
});
it("遇到 403 不发后续请求，已返回的项也不生成文件", async () => {
  const { create } = mount((i) => (i === 1 ? fail(403) : undefined));
  const panel = await choose(3);
  fireEvent.click(panel.getByRole("button", { name: "导出 ZIP" }));
  await panel.findByText("无权读取");
  expect(panel.queryByText("已加入 ZIP")).toBeNull();
  expect(exportsSent()).toHaveLength(2);
  expect(create).not.toHaveBeenCalled();
});
it.each(["cancel", "env", "revoke"])("%s 之后迟回不下载或继续取下一项", async (reason) => {
  let resolve!: (r: Response) => void;
  const wait = new Promise<Response>((done) => {
    resolve = done;
  });
  const { router, client, create } = mount(() => wait);
  const panel = await choose(3);
  fireEvent.click(panel.getByRole("button", { name: "导出 ZIP" }));
  await waitFor(() => expect(exportsSent()).toHaveLength(1));
  if (reason === "cancel") fireEvent.click(panel.getByRole("button", { name: "取消" }));
  if (reason === "env")
    await act(async () => {
      await router.navigate("/console/env/other/apps/templates");
    });
  if (reason === "revoke")
    act(() => {
      client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions: [] });
    });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await act(async () => {
    resolve(new Response(raw(0)));
    await wait;
  });
  expect(exportsSent()).toHaveLength(1);
  expect(create).not.toHaveBeenCalled();
});
it("无模板读权不查列表", async () => {
  mount(undefined, []);
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(requests).toEqual([]);
});
it("归档文件名拒绝目录、设备名、危险字符及超长重名", () => {
  const names = ["../CON", "a\\..\\b", "文件名".repeat(90), "a/b", "a:b", "\u202E", ".", ""].map((name, i) =>
    entryName({ ...items[0], name }, i),
  );
  expect(new Set(names).size).toBe(names.length);
  for (const n of names) {
    expect(n).toMatch(/^\d{3}-[\p{L}\p{N}_-]+-v1\.json$/u);
    expect(new TextEncoder().encode(n).length).toBeLessThan(255);
  }
  expect(exportable({ ...items[0], version: ".." })).toBe(false);
});
it.each(["id", "version", "revision", "format", "malformed", "unexpected-status"])(
  "%s 不符时不接受回执",
  async (key) => {
    const template = { ...items[0], [key]: "other" };
    const res =
      key === "malformed"
        ? new Response("not json")
        : Response.json(
            { formatVersion: key === "format" ? 1 : 2, template },
            { status: key === "unexpected-status" ? 202 : 200 },
          );
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => res),
    );
    const result = await readExport(env, items[0]);
    expect(result.state).not.toBe("verified");
    expect("bytes" in result).toBe(false);
  },
);
