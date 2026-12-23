import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import type { Host, Me } from "@/lib/types";
import { HostsPage } from "../HostsPage";

const calls: { url: string; method: string; body: string }[] = [];

/** 两个环境；node-1 上装着东西，有两块盘；node-2 是空的，离线。 */
function open(path = "/hosts") {
  calls.length = 0;
  const facts = { os: "Ubuntu 24.04", arch: "amd64", cpu: 4, memory: 8 * 2 ** 30, ips: ["10.0.0.1"], disks: [{ path: "/", total: 50 * 2 ** 30, free: 10 * 2 ** 30 }, { path: "/data", total: 500 * 2 ** 30, free: 400 * 2 ** 30 }] };
  const hosts = [
    { id: "h1", env: "e1", name: "node-1", ip: "10.0.0.1", online: true, lastSeen: 1, facts, installs: [{ id: "i1", name: "搜索", package: "es" }] },
    { id: "h2", env: "e1", name: "node-2", ip: "10.0.0.2", online: false, lastSeen: 1, facts: { ...facts, disks: null }, installs: [] },
  ] as unknown as Host[];
  const me = { user: { username: "wang", role: "operator" }, envs: [{ id: "e1", name: "测试" }, { id: "e2", name: "生产" }] } as unknown as Me;
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (init?.method && init.method !== "GET") { calls.push({ url, method: init.method, body: String(init.body ?? "") }); return new Response("{}"); }
    return new Response(JSON.stringify(url === "/api/me" ? me : hosts), { status: 200 });
  });
  const client = new QueryClient();
  client.setQueryData(["me"], me);
  const router = createMemoryRouter([{ path: "/hosts", element: <HostsPage /> }], { initialEntries: [path] });
  render(<ConfigProvider locale={zhCN} button={{ autoInsertSpace: false }}><App><QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider></App></ConfigProvider>);
}
const inRow = (name: string, button: string) => [...screen.getByText(name).closest("tr")!.querySelectorAll("button")].find((b) => b.textContent === button)!;

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("磁盘看剩得最多的分区，每个分区都写在提示里；装了什么点得开", async () => {
  open();
  const config = await screen.findByText("4 核 · 8.0 GB · 磁盘剩 400 GB");
  expect(config.title).toBe("/ 剩 10 GB，共 50 GB\n/data 剩 400 GB，共 500 GB");
  expect(screen.getByText("4 核 · 8.0 GB")).toBeTruthy(); // 还没报过磁盘的不瞎写
  expect(screen.getByRole("link", { name: "搜索" }).getAttribute("href")).toBe("/installs/i1");
});

it("空的机器能换环境，装着东西的不能", async () => {
  open();
  await screen.findByText("node-2");
  fireEvent.click(inRow("node-1", "修改"));
  expect(await screen.findByText("装着 搜索，卸载以后才能换")).toBeTruthy();
  expect((screen.getByLabelText("环境") as HTMLInputElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "取消" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(inRow("node-2", "修改"));
  fireEvent.mouseDown(await screen.findByLabelText("环境"));
  fireEvent.click(await screen.findByTitle("生产"));
  fireEvent.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(calls).toHaveLength(1));
  expect(JSON.parse(calls[0].body)).toEqual({ env: "e2", name: "node-2", ip: "10.0.0.2" });
});

it("装着东西的不让删，说清楚怎么办；离线的说明节点程序什么时候卸", async () => {
  open();
  await screen.findByText("node-2");
  fireEvent.click(inRow("node-1", "删除"));
  expect(await screen.findByText(/上面还装着 搜索。先把它们卸载/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "知道了" }));
  fireEvent.click(inRow("node-2", "删除"));
  expect(await screen.findByText(/它现在离线，等连得上平台时再卸/)).toBeTruthy();
  expect(calls).toEqual([]);
});

it("直接打开接入对话框时，原来就有的机器不算刚接进来的", async () => {
  open("/hosts?join=1");
  await screen.findByRole("dialog");
  expect(screen.queryByText(/接进来了/)).toBeNull();
});
