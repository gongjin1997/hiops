import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { MemoryRouter } from "react-router";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { envKeys } from "@/lib/env";
import { StepFields } from "../sections/StepFields";
import { NewHostParameter } from "../sections/NewHostParameter";
import { stackValues } from "../parameters";
import type { TemplateParam } from "../api";

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json({ items: [], total: 0 })),
  );
});
afterEach(() => {
  cleanup();
  const writes = vi.mocked(fetch).mock.calls.filter(([, req]) => req?.method !== "GET");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  expect(writes).toEqual([]);
});
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByRole("textbox", { name }), { target: { value } });
const create = "新建并选用";
const title = "新建主机参数";
const box = () => screen.getByRole("combobox", { name: "主机参数" });
const chooseNew = async () => {
  fireEvent.mouseDown(box());
  fireEvent.click(await screen.findByText(title));
  return within(await screen.findByRole("dialog"));
};
const known: TemplateParam = { key: " text ", type: "string", defaultValue: "keep" };

function field(config: Record<string, unknown>, params: TemplateParam[] = [known], editable = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "app" }]);
  const update = vi.fn(),
    add = vi.fn();
  function view(locked: boolean, key = "step") {
    return (
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <App>
          <QueryClientProvider client={client}>
            <MemoryRouter>
              <ConfirmProvider>
                <StepFields
                  env="lab"
                  params={params}
                  step={{ key, name: key, type: "script", config }}
                  config={config}
                  update={update}
                  issues={[]}
                  readOnly={locked}
                  addHostParam={editable ? add : undefined}
                  fields={[{ type: "hosts", key: "hosts", required: true }]}
                />
              </ConfirmProvider>
            </MemoryRouter>
          </QueryClientProvider>
        </App>
      </ConfigProvider>
    );
  }
  const { rerender } = render(view(false));
  return { add, update, changeStep: (locked: boolean, key?: string) => rerender(view(locked, key)) };
}

describe("步骤内主机参数", () => {
  it("首个参数新建、选用只改当前主机字段，留待建栈提供主机", async () => {
    const config = { hosts: [], execUser: "service", retained: false };
    const { add, update } = field(config);
    await chooseNew();
    change("参数名", " web.nodes ");
    change("显示名称", " 门户主机 ");
    click(create);
    const param = { key: "web.nodes", type: "host", label: "门户主机", required: true };
    expect(add.mock.calls).toEqual([[param]]);
    expect(update.mock.calls).toEqual([[{ ...config, hosts: "${web.nodes}" }]]);
    expect(stackValues([param], new Map()).rows[0].missing).toBe(true);
    expect(stackValues([param], new Map([[param.key, { type: "host", value: "lab1,lab2" }]])).inputs).toEqual({
      "web.nodes": "lab1,lab2",
    });
  });
  it("旧 hostInfos 引用取消后原样保留，确认只更新旧键", async () => {
    const { add, update } = field({ hostInfos: "${old[1,0]}", extra: false }, [{ key: "old", type: "hosts" }]);
    await chooseNew();
    change("参数名", "later");
    click("取消");
    expect(update).not.toHaveBeenCalled();
    expect(add).not.toHaveBeenCalled();
    await chooseNew();
    change("参数名", "nodes2");
    click(create);
    expect(add.mock.calls).toEqual([[{ key: "nodes2", type: "host", required: true }]]);
    expect(update.mock.calls).toEqual([[{ hostInfos: "${nodes2}", extra: false }]]);
  });
  it("拒绝重名、空键、超长、主机列表下标及无法引用的键，按字符计数", async () => {
    const createParam = vi.fn();
    render(<NewHostParameter params={[known]} onCancel={() => {}} onCreate={createParam} replacing={false} />);
    for (const value of ["", "text", " text ", "two words", "a.b.c", "a[0]", "a-b", "${a}", "x".repeat(129)]) {
      change("参数名", value);
      click(create);
      expect(screen.getByRole("alert")).toBeTruthy();
      expect(createParam).not.toHaveBeenCalled();
    }
    change("参数名", "x".repeat(128));
    change("显示名称", "𠀀".repeat(129));
    click(create);
    expect(createParam).not.toHaveBeenCalled();
    change("显示名称", "𠀀".repeat(128));
    click(create);
    expect(createParam).toHaveBeenCalledWith({
      key: "x".repeat(128),
      label: "𠀀".repeat(128),
      type: "host",
      required: true,
    });
  });
  it("取消替换具体主机不修改目标或参数", async () => {
    const { add, update } = field({ hosts: ["lab1"] });
    click(title);
    change("参数名", "nodes");
    click("取消");
    expect(screen.getByText("lab1")).toBeTruthy();
    expect(add).not.toHaveBeenCalled();
    expect(update).not.toHaveBeenCalled();
  });
  it("切步骤或权限后不能提交旧输入", async () => {
    const { add, update, changeStep } = field({});
    await chooseNew();
    change("参数名", "old");
    changeStep(false, "next");
    expect(screen.queryByRole("dialog")).toBeNull();
    await chooseNew();
    expect(screen.getByLabelText("参数名").getAttribute("value")).toBe("");
    changeStep(true, "next");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByText(title)).toBeNull();
    expect(add).not.toHaveBeenCalled();
    expect(update).not.toHaveBeenCalled();
  });
  it("没有模板参数写入口时保留原具体主机选择和已声明的主机类型", async () => {
    const { update } = field({}, [known, { key: "old", type: "hosts", label: "旧主机" }], false);
    expect(screen.getByText("选择主机")).toBeTruthy();
    click("主机参数");
    fireEvent.mouseDown(box());
    fireEvent.click(await screen.findByText("旧主机"));
    expect(screen.queryByText(title)).toBeNull();
    expect(update).toHaveBeenLastCalledWith({ hosts: "${old}" });
  });
});
