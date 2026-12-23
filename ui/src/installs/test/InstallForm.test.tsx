import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import type { Host, InstallDetail, InstallRow, Me, Package } from "@/lib/types";
import { InstallForm } from "../InstallForm";

const calls: { method: string; url: string; body: Record<string, unknown> }[] = [];
const pack = (version: string, upgrade: boolean) => ({
  name: "db", version, spec: {
    name: "db", title: "数据库", version, kind: "base", description: "", requires: { arch: null, cpu: 0, memory: 0, disk: 0 },
    hosts: [{ role: "node", title: "机器", help: "", min: 1, max: 0 }],
    params: [{ name: "PORT", title: "端口", type: "port", default: "3306", optional: false, help: "", options: null, generate: false, from: "", on: null },
      { name: "PASSWORD", title: "密码", type: "password", default: null, optional: false, help: "", options: null, generate: false, from: "", on: null }],
    install: [{ name: "装" }], upgrade: upgrade ? [{ name: "升" }] : null, uninstall: null, check: null, outputs: null,
  },
}) as unknown as Package;

/** 库里有 1.0、1.1 两个版本，h1 上装着 1.0。 */
function open(path: string, over: Partial<InstallDetail> = {}, upgrade = true) {
  calls.length = 0;
  const detail = {
    id: "i1", name: "旧库", package: "db", title: "数据库", kind: "base", version: "1.0", target: "1.0", status: "ok", action: "install", hosts: ["node-1"], latest: "1.1",
    roles: [{ role: "node", title: "机器", hosts: [{ id: "h1", name: "node-1", ip: "10.0.0.1", online: true, deleted: false }] }],
    params: { PORT: "3307", PASSWORD: "" }, sources: [], outputs: [], usedBy: [], versions: ["1.1", "1.0"], last: "r9", removedAt: null, ...over,
  } as unknown as InstallDetail;
  const hosts = ["h1", "h2"].map((id, i) => ({ id, name: `node-${i + 1}`, ip: `10.0.0.${i + 1}`, online: true, installs: [], facts: { arch: "amd64", cpu: 4, memory: 8e9, disks: [{ path: "/", total: 2e11, free: 1e11 }] } })) as unknown as Host[];
  const me = { user: { username: "wang", role: "operator" }, envs: [{ id: "e1", name: "默认环境" }] } as unknown as Me;
  const values: Record<string, unknown> = { "/api/me": me, "/api/packages": [pack("1.1", upgrade), pack("1.0", upgrade)], "/api/hosts?env=e1": hosts, "/api/installs/i1": detail,
    "/api/installs?env=e1": detail.removedAt ? [] : [detail as InstallRow] };
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (init?.method && init.method !== "GET") { calls.push({ method: init.method, url, body: JSON.parse(String(init.body)) }); return new Response(JSON.stringify({ id: "i2" })); }
    return new Response(JSON.stringify(values[url]), { status: 200 });
  });
  const client = new QueryClient();
  client.setQueryData(["me"], me);
  const router = createMemoryRouter([{ path: "/installs/new", element: <InstallForm /> }, { path: "/installs/:id/change", element: <InstallForm /> }, { path: "*", element: <p>走了</p> }], { initialEntries: [path] });
  render(<ConfigProvider button={{ autoInsertSpace: false }}><App><QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider></App></ConfigProvider>);
}
const submit = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("升级没做完时改设置：接着上次要装的版本，不能同时换机器，带上是照着哪次填的", async () => {
  open("/installs/i1/change", { status: "failed", action: "upgrade", target: "1.1" });
  expect(await screen.findByText("1.1（上次没装完的）")).toBeTruthy();
  expect(screen.getByText(/这次只换版本/)).toBeTruthy();
  submit("保存并执行");
  await screen.findByText("走了");
  expect(calls[0]).toMatchObject({ method: "PUT", url: "/api/installs/i1", body: { version: "1.1", base: "r9", hosts: { node: ["h1"] }, params: { PORT: "3307", PASSWORD: "" } } });
});

it("升级没做完时选回原来的版本，执行的也是升级步骤", async () => {
  open("/installs/i1/change?version=1.0", { status: "failed", action: "upgrade", target: "1.1" });
  expect(await screen.findByText("1.0（原来的）")).toBeTruthy();
  expect(screen.getByText(/这次只换版本/)).toBeTruthy();
  expect(screen.getByText("升")).toBeTruthy();
  expect(screen.queryByText("装")).toBeNull();
});

it("回退提醒数据不会还原；没有专门的升级步骤时可以一起换机器", async () => {
  open("/installs/i1/change?version=1.0", { version: "1.1", target: "1.1" }, false);
  expect(await screen.findByText(/升级时改过的数据不会还原/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "回退到 1.0" })).toBeTruthy();
  expect(screen.queryByText(/这次只换版本/)).toBeNull();
});

it("再装一次：照原来的名字、机器、参数填好，密码空着用以前的", async () => {
  open("/installs/new?package=db&like=i1", { status: "removed", removedAt: 1 });
  expect((await screen.findByLabelText<HTMLInputElement>("名称")).value).toBe("旧库");
  expect(screen.getByPlaceholderText("空着就用以前的")).toBeTruthy();
  submit("安装");
  await screen.findByText("走了");
  expect(calls[0]).toMatchObject({ method: "POST", url: "/api/installs", body: { name: "旧库", version: "1.0", like: "i1", hosts: { node: ["h1"] }, params: { PORT: "3307" } } });
});

it("新装时密码要填；机器上已经有同一个软件会提醒", async () => {
  open("/installs/new?package=db");
  fireEvent.mouseDown(await screen.findByLabelText("机器"));
  fireEvent.click(await screen.findByTitle("node-1"));
  expect(await screen.findByText(/node-1 上已经装着“旧库”/)).toBeTruthy();
  submit("安装");
  expect(await screen.findByText("请填“密码”")).toBeTruthy();
  await waitFor(() => expect(calls).toEqual([]));
});
