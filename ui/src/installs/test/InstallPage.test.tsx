import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import type { InstallDetail, Me, Run, Task } from "@/lib/types";
import { InstallPage } from "../InstallPage";

const calls: string[] = [];
const task = (step: number, status: Task["status"], error = ""): Task => ({
  id: step + 1, step, hostId: "h1", hostName: "node-1", hostIp: "10.0.0.1", online: true, role: "node", status, attempt: 1, error, startedAt: 1, finishedAt: 2,
});

/** 打开一套装过 1.0.0 的安装，最近一次执行由 run 决定。 */
function open(run: Partial<Run>, role: Me["user"]["role"] = "operator", version = "1.0.0") {
  calls.length = 0;
  const last: Run = {
    id: "r1", action: "upgrade", version: "1.1.0", oldVersion: version, steps: [{ name: "下发", kind: "prepare", timeout: 60 }, { name: "启动", kind: "run", timeout: 60 }, { name: "能打开", kind: "http", timeout: 60 }],
    status: "failed", createdBy: "wang", createdAt: 1, finishedAt: 2, tasks: [task(0, "success"), task(1, "success"), task(2, "failed", "连不上\n第二行")], ...run,
  };
  const detail: InstallDetail = {
    id: "i1", name: "某服务", package: "svc", title: "某服务", kind: "product", version, target: "1.1.0", status: "failed", action: last.action, hosts: ["node-1"], latest: "", updatedAt: 1, checkedAt: null,
    roles: [], params: {}, sources: [], outputs: [], usedBy: [], versions: ["1.1.0", "1.0.0"], canCheck: true, canUninstall: true, canBack: version !== "" && last.action !== "uninstall" && last.action !== "check", last: "r1", run: last, runs: [last], createdBy: "wang", createdAt: 1, env: "e1", address: "", outdated: false, removedAt: null,
  };
  const client = new QueryClient();
  const me: Me = { user: { username: "wang", role } as Me["user"], envs: [{ id: "e1", name: "默认环境" }] as Me["envs"], settings: { site: "", timezone: "Asia/Shanghai" }, version: "1", addresses: [], importDir: "" };
  client.setQueryData(["me"], me);
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (init?.method && init.method !== "GET") calls.push(`${init.method} ${url} ${String(init.body ?? "")}`.trim());
    const value = url === "/api/me" ? me : url === "/api/installs/i1" ? detail : url.includes("/log") ? { text: "", next: 0, size: 0 } : [];
    return new Response(JSON.stringify(value), { status: 200 });
  });
  const router = createMemoryRouter([{ path: "/installs/:id", element: <InstallPage /> }], { initialEntries: ["/installs/i1"] });
  render(<ConfigProvider button={{ autoInsertSpace: false }}><App><QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider></App></ConfigProvider>);
}
const names = () => screen.getAllByRole("button").map((b) => b.textContent).filter((x) => ["重试", "从头再做", "跳过", "接着做", "重新检查"].includes(x ?? "") || /^(回到|改回)/.test(x ?? ""));

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("升级没做成：说清在哪台、为什么，给重试、从头再做、回退和跳过", async () => {
  open({});
  expect(await screen.findByText("“能打开”在 node-1 上没做成")).toBeTruthy();
  expect(names()).toEqual(["重试", "从头再做", "回到 1.0.0", "跳过"]);
  fireEvent.click(screen.getByRole("button", { name: "从头再做" }));
  await waitFor(() => expect(calls).toEqual(['PUT /api/installs/i1 {"version":"1.1.0","base":"r1"}']));
});

it("能回到原来的样子，重试接着上次的执行", async () => {
  open({});
  fireEvent.click(await screen.findByRole("button", { name: "回到 1.0.0" }));
  await waitFor(() => expect(calls).toEqual(['PUT /api/installs/i1 {"back":true,"base":"r1"}']));
  cleanup();
  open({ action: "update", version: "1.0.0" });
  expect(await screen.findByRole("button", { name: "改回原来的设置" })).toBeTruthy();
  cleanup();
  open({});
  fireEvent.click(await screen.findByRole("button", { name: "重试" }));
  await waitFor(() => expect(calls).toEqual(["POST /api/runs/r1/retry {}"]));
});

it("第一次安装没得回退，第一步就失败时没有从头再做", async () => {
  open({ action: "install", oldVersion: "", tasks: [task(0, "failed", "磁盘不够")] }, "operator", "");
  expect(await screen.findByText("“下发”在 node-1 上没做成")).toBeTruthy();
  expect(names()).toEqual(["重试", "跳过"]);
});

it("检查没过只能重新检查；卸载没做完不能回退；停在半路可以接着做", async () => {
  open({ action: "check", version: "1.0.0", tasks: [task(1, "failed", "进程不在"), task(2, "failed", "连不上")] });
  await screen.findByText("“能打开”在 node-1 上没过"); // 每一项没过的都说出来
  expect(screen.getByText("“启动”在 node-1 上没过")).toBeTruthy();
  expect(names()).toEqual(["重新检查", "从头再做"]);
  cleanup();
  open({ action: "uninstall" });
  await screen.findByText("“能打开”在 node-1 上没做成");
  expect(names()).toEqual(["重试", "跳过"]);
  cleanup();
  open({ status: "stopped", tasks: [task(0, "success"), task(1, "canceled")] });
  await screen.findByText("停在半路，没有做完");
  expect(names()).toEqual(["回到 1.0.0", "从头再做", "接着做"]);
});

it("只读的人看得到原因，没有按钮", async () => {
  open({}, "viewer");
  expect(await screen.findByText(/连不上/)).toBeTruthy();
  expect(names()).toEqual([]);
});
