// 确认框键盘与焦点回归（DESIGN.md 5.14、8.3）：
// 1. L2 确认框打开后默认焦点落在“取消”，避免误回车触发危险操作；
// 2. L3 输入确认打开后焦点落在确认输入框，输入完全一致前危险按钮保持禁用，回车不提交。
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, renderHook, screen, waitFor } from "@testing-library/react";
import { ConfigProvider } from "antd";
import type { ReactNode } from "react";
import { ConfirmProvider, useConfirm } from "../Confirm";

afterEach(cleanup);

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <ConfigProvider button={{ autoInsertSpace: false }}>
      <ConfirmProvider>{children}</ConfirmProvider>
    </ConfigProvider>
  );
}

describe("ConfirmProvider 焦点与 L2/L3 确认门禁（DESIGN.md 5.14）", () => {
  it("L2 确认框默认聚焦“取消”，点取消返回 false", async () => {
    const { result } = renderHook(useConfirm, { wrapper: Wrapper });
    let resolved: boolean | undefined;
    act(() => {
      void result.current({
        title: "移除成员“王敏”？",
        content: "移除后她将无法访问这个环境。",
        okText: "移除",
        danger: true,
      }).then((v) => { resolved = v; });
    });

    const cancel = await screen.findByRole("button", { name: "取消" });
    await waitFor(() => expect(document.activeElement).toBe(cancel));
    fireEvent.click(cancel);
    await waitFor(() => expect(resolved).toBe(false));
  });

  it("L3 输入确认聚焦输入框，完全一致前危险按钮禁用，匹配后提交并返回 true", async () => {
    const onOk = vi.fn().mockResolvedValue(undefined);
    const { result } = renderHook(useConfirm, { wrapper: Wrapper });
    let resolved: boolean | undefined;
    act(() => {
      void result.current({
        title: "删除环境“华东生产”",
        content: "删除后配置和历史记录不可恢复。",
        okText: "确认删除",
        danger: true,
        productionLabel: "生产 · 华东生产",
        typeKind: "environment",
        typeToConfirm: "华东生产",
        onOk,
      }).then((v) => { resolved = v; });
    });

    const input = await screen.findByRole("textbox");
    await waitFor(() => expect(document.activeElement).toBe(input));
    const okBtn = screen.getByRole("button", { name: "确认删除" }) as HTMLButtonElement;
    expect(okBtn.disabled).toBe(true);
    expect(screen.getByText("生产 · 华东生产")).toBeTruthy();

    fireEvent.change(input, { target: { value: "华东" } });
    fireEvent.keyDown(input, { key: "Enter", keyCode: 13 });
    expect(okBtn.disabled).toBe(true);
    expect(onOk).not.toHaveBeenCalled();

    fireEvent.change(input, { target: { value: "华东生产" } });
    expect(okBtn.disabled).toBe(false);
    fireEvent.click(okBtn);
    await waitFor(() => expect(resolved).toBe(true));
    expect(onOk).toHaveBeenCalledOnce();
  });
});
