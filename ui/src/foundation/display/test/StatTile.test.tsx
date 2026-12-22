import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it } from "vitest";
import { msg } from "@/i18n";
import { StatTile } from "@/foundation";

afterEach(cleanup);

it("没有数时不写单位；能点的整张卡是链接", () => {
  const { container } = render(<MemoryRouter>
    <StatTile label="异常主机" value={msg.common.empty} unit="台" />
    <StatTile label="失败执行" value={3} unit="次" to="/runs" />
  </MemoryRouter>);
  expect(screen.queryByText("台")).toBeNull();
  expect(screen.getByText("次")).toBeTruthy();
  expect(container.querySelectorAll("a")).toHaveLength(1);
  expect(screen.getByRole("link").textContent).toContain("失败执行");
});
