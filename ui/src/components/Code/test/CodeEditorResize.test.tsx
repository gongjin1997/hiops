import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { CodeEditor, CodeViewer } from "../Code";

vi.mock("../CodeEditorImpl", () => ({ default: () => null }));
afterEach(cleanup);

const props = { language: "text" as const, ariaLabel: "草稿", value: "one" };
const handle = () => screen.getByRole("separator", { name: "草稿 · 调整编辑器高度" });
function size(n: number) {
  const grip = handle();
  expect(grip.getAttribute("aria-valuenow")).toBe(String(n));
  expect(document.getElementById(grip.getAttribute("aria-controls")!)?.style.height).toBe(n + "px");
}
function start(pointerId = 1) {
  const grip = handle();
  const capture = vi.fn(),
    release = vi.fn();
  Object.assign(grip, { setPointerCapture: capture, releasePointerCapture: release });
  fireEvent.pointerDown(grip, { pointerId, button: 0, clientY: 150 });
  expect(capture).toHaveBeenCalledWith(pointerId);
  return { grip, capture, release };
}
describe("代码编辑器调整高度", () => {
  it("默认 240，只响应本次拖动，松开后不写内容或触发保存", () => {
    const onChange = vi.fn(),
      onSave = vi.fn();
    render(<CodeEditor {...props} onChange={onChange} onSave={onSave} />);
    size(240);
    const { grip, capture } = start();
    fireEvent.pointerDown(grip, { pointerId: 2, clientY: 0 });
    expect(capture).toHaveBeenCalledTimes(1);
    fireEvent.pointerMove(grip, { pointerId: 2, clientY: 350 });
    size(240);
    fireEvent.pointerMove(grip, { pointerId: 1, clientY: 254 });
    size(344);
    fireEvent.pointerUp(grip, { pointerId: 1, clientY: 254 });
    fireEvent.pointerMove(grip, { pointerId: 1, clientY: 450 });
    size(344);
    expect(onChange).not.toHaveBeenCalled();
    expect(onSave).not.toHaveBeenCalled();
  });
  it.each([140, 240, 320])("显式最小高度 %i 适用于拖动、键盘及复位", (minHeight) => {
    render(<CodeEditor {...props} minHeight={minHeight} />);
    const { grip } = start();
    fireEvent.pointerMove(grip, { pointerId: 1, clientY: 30 });
    size(minHeight);
    fireEvent.pointerUp(grip, { pointerId: 1 });
    fireEvent.keyDown(grip, { key: "ArrowDown" });
    size(minHeight + 20);
    fireEvent.keyDown(grip, { key: "ArrowUp" });
    size(minHeight);
    fireEvent.keyDown(grip, { key: "ArrowUp" });
    size(minHeight);
    fireEvent.keyDown(grip, { key: "ArrowDown" });
    fireEvent.keyDown(grip, { key: "Home" });
    size(minHeight);
  });
  it("取消、丢失捕获、右键与 Esc 不留下拖动", () => {
    render(<CodeEditor {...props} />);
    const { grip, release } = start();
    fireEvent.pointerMove(grip, { pointerId: 1, clientY: 200 });
    size(290);
    fireEvent.keyDown(grip, { key: "Escape" });
    expect(release).toHaveBeenCalledWith(1);
    size(240);
    fireEvent.pointerDown(grip, { pointerId: 3, clientY: 100, button: 2 });
    fireEvent.pointerMove(grip, { pointerId: 3, clientY: 350 });
    size(240);
    start(4);
    fireEvent.pointerMove(grip, { pointerId: 4, clientY: 190 });
    fireEvent.pointerCancel(grip, { pointerId: 4 });
    fireEvent.pointerMove(grip, { pointerId: 4, clientY: 220 });
    size(240);
    start(5);
    fireEvent.lostPointerCapture(grip, { pointerId: 5 });
    fireEvent.pointerMove(grip, { pointerId: 5, clientY: 230 });
    size(240);
  });
  it("全屏隐藏拖动条，按钮与 Esc 均回到原高度，Esc 不退出外层抽屉", () => {
    const outer = vi.fn();
    render(
      <div onKeyDown={outer}>
        <CodeEditor {...props} />
      </div>,
    );
    const { grip } = start();
    fireEvent.pointerMove(grip, { pointerId: 1, clientY: 270 });
    fireEvent.pointerUp(grip, { pointerId: 1 });
    size(360);
    for (const esc of [true, false]) {
      fireEvent.click(screen.getByRole("button", { name: "全屏" }));
      expect(screen.queryByRole("separator")).toBeNull();
      const exit = screen.getByRole("button", { name: "退出全屏" });
      if (esc) fireEvent.keyDown(exit, { key: "Escape" });
      else fireEvent.click(exit);
      size(360);
    }
    expect(outer).not.toHaveBeenCalled();
  });
  it("填满与只读不出现拖动条，切回普通编辑后重新遵守最小高度", () => {
    const { rerender } = render(<CodeEditor {...props} minHeight={140} />);
    fireEvent.keyDown(handle(), { key: "ArrowDown" });
    size(160);
    rerender(<CodeEditor {...props} fill />);
    expect(screen.queryByRole("separator")).toBeNull();
    rerender(<CodeEditor {...props} readOnly />);
    expect(screen.queryByRole("separator")).toBeNull();
    rerender(<CodeEditor {...props} minHeight={320} />);
    size(320);
    rerender(<CodeViewer {...props} />);
    expect(screen.queryByRole("separator")).toBeNull();
  });
  it("多个编辑区独立，文本重绘保留高度", () => {
    const pair = (value: string) => (
      <>
        <CodeEditor {...props} value={value} />
        <CodeEditor {...props} ariaLabel="第二份" />
      </>
    );
    const { rerender } = render(pair("a"));
    fireEvent.keyDown(handle(), { key: "ArrowDown" });
    rerender(pair("b"));
    size(260);
    const other = screen.getByRole("separator", { name: "第二份 · 调整编辑器高度" });
    expect(other.getAttribute("aria-valuenow")).toBe("240");
    expect(other.getAttribute("aria-controls")).not.toBe(handle().getAttribute("aria-controls"));
  });
});
