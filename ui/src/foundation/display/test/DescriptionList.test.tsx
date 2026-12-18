// 描述列表（DESIGN.md 5.10）：跟在值后面的说明走 hint，由底座和值隔开；空值写“—”。
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { DescriptionList } from "@/foundation";

afterEach(cleanup);

it("hint 跟在值后面、和值分成两个元素排在一组里，不再拼成“3 / 3仅含本次返回的节点”", () => {
  render(<DescriptionList items={[
    { label: "本页在线节点", value: "3 / 3", hint: "仅含本次返回的节点" },
    { label: "本页主控", value: 0, hint: "登记记录，未探测应答" },
    { label: "说明", value: undefined },
  ]} />);
  const value = screen.getByText("3 / 3");
  const hint = screen.getByText("仅含本次返回的节点");
  expect(value).not.toBe(hint);
  expect(value.parentElement).toBe(hint.closest(".ant-flex"));
  expect(value.parentElement?.classList.contains("ant-flex")).toBe(true);
  // 数字 0 照常显示，不当成空值
  expect(screen.getByText("0")).toBeTruthy();
  expect(screen.getByText("—")).toBeTruthy();
});
