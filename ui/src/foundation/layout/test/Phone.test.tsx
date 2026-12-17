// 手机布局（DESIGN.md 3.6）：底座按视口宽度改排，业务页面不用各自判断。
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Button, ConfigProvider } from "antd";
import { msg } from "@/i18n";
import { DataTable, LOADED, SplitPanel, type Column } from "@/foundation";
import { Toolbar } from "../../toolbar/Toolbar";
import { PHONE_QUERY, usePhone } from "@/lib/compat/useMedia";

let phone = true;
function stubMedia() {
  vi.stubGlobal("matchMedia", (query: string) => ({
    // 手机断点和“整页滚动”都按 max-width 767 判断
    matches: phone && query.includes("max-width: 767px"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }));
}

beforeEach(() => { phone = true; stubMedia(); });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function Probe() {
  return <span>{usePhone() ? "phone" : "desk"}</span>;
}

it("usePhone 跟着视口断点走", () => {
  expect(PHONE_QUERY).toBe("(max-width: 767px)");
  render(<Probe />);
  expect(screen.getByText("phone")).toBeTruthy();
  cleanup();
  phone = false;
  render(<Probe />);
  expect(screen.getByText("desk")).toBeTruthy();
});

it("分栏卡片在手机上改成上下排：没有拖动线，侧栏在前；侧栏在右时排到后面", () => {
  const view = render(<SplitPanel side={<div>侧栏</div>}><div>主栏</div></SplitPanel>);
  const panes = [...view.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"));
  expect(panes).toEqual(["side", "main"]);
  expect(view.container.querySelector(".ant-splitter-bar")).toBeNull();
  cleanup();
  const end = render(<SplitPanel side={<div>侧栏</div>} sidePosition="end"><div>主栏</div></SplitPanel>);
  expect([...end.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"))).toEqual(["main", "side"]);
});

it("工具栏在手机上把下拉筛选全部收进“更多筛选”，搜索框和操作都还在", () => {
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <Toolbar
        search={{ value: "", onChange: () => undefined, placeholder: "搜索主机" }}
        filters={[{ key: "status", label: "状态", value: undefined, onChange: () => undefined, options: [{ value: "a", label: "甲" }] }]}
        onRefresh={() => undefined}
        actions={<Button type="primary">新建</Button>}
      />
    </ConfigProvider>,
  );
  expect(screen.getByPlaceholderText("搜索主机")).toBeTruthy();
  expect(screen.getByRole("button", { name: new RegExp(msg.common.moreFilters) })).toBeTruthy();
  expect(screen.queryByRole("combobox", { name: "状态" })).toBeNull();
  expect(screen.getByRole("button", { name: "新建" })).toBeTruthy();
});

interface Row { id: string; name: string; ip: string }
const COLUMNS: Column<Row>[] = [
  { key: "name", title: "主机名", dataIndex: "name" },
  { key: "ip", title: "地址", dataIndex: "ip" },
];

it("表格在手机上不固定首列，分页用简洁样式", () => {
  const view = render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  );
  expect(view.container.querySelector(".ant-table-cell-fix-left, .ant-table-cell-fix-start")).toBeNull();
  expect(view.container.querySelector(".ant-pagination-simple")).not.toBeNull();
  cleanup();
  phone = false;
  const desk = render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  );
  expect(desk.container.querySelector(".ant-table-cell-fix-left, .ant-table-cell-fix-start")).not.toBeNull();
  expect(desk.container.querySelector(".ant-pagination-simple")).toBeNull();
});
