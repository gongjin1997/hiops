// 对话框表单（DESIGN.md 5.14）：打开后焦点落在第一个能填的字段上，跳过禁用和只读的；没有能填的字段时留在对话框里；
// 入场动画结束前焦点已经被页面放到对话框里别处的，不再抢走。
// 组件库在打开时把焦点给对话框自己，字段上的 autoFocus 在挂载时对话框还没进文档，常常不生效，所以由 FormModal 统一做。
import { useEffect, useRef, useState } from "react";
import { afterEach, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ConfigProvider, Form, Input } from "antd";
import { FormModal } from "../Forms";

afterEach(cleanup);

function open(children: React.ReactNode, readOnly = false) {
  render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <FormModal open title="编辑配置项" readOnly={readOnly} onClose={() => undefined} onSubmit={() => undefined}>
        {children}
      </FormModal>
    </ConfigProvider>,
  );
}

it("打开后焦点在第一个能填的字段上，跳过禁用和只读的，不停在关闭按钮上", async () => {
  open(
    <Form layout="vertical">
      <Form.Item label="编号"><Input aria-label="编号" disabled /></Form.Item>
      <Form.Item label="来源"><Input aria-label="来源" readOnly /></Form.Item>
      <Form.Item label="键"><Input aria-label="键" /></Form.Item>
      <Form.Item label="说明"><Input.TextArea aria-label="说明" /></Form.Item>
    </Form>,
  );
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("键")));
});

it("没有能填的字段时（读取中、只读说明），焦点留在对话框里，不丢到页面上", async () => {
  open(<p>正在读取配置项</p>, true);
  const dialog = await screen.findByRole("dialog");
  await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true));
});

/** 挂载后马上把焦点放到“复制请求编号”按钮上，模拟入场动画结束前就出现的错误反馈 */
function EarlyFeedback() {
  const ref = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const t = setTimeout(() => ref.current?.focus(), 0);
    return () => clearTimeout(t);
  }, []);
  return (
    <>
      <Form layout="vertical"><Form.Item label="键"><Input aria-label="键" /></Form.Item></Form>
      <button ref={ref} type="button">复制请求编号</button>
    </>
  );
}

it("入场动画结束前焦点已经在对话框里别处的，不抢回第一个字段", async () => {
  // 关掉动画时，组件库在挂载后的下一轮才通知“已打开”（焦点处理在这个回调里），比 EarlyFeedback 的 setTimeout(0) 晚；
  // 总是把焦点挪到第一个字段的写法在这里会失败
  render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <FormModal open title="编辑配置项" onClose={() => undefined} onSubmit={() => undefined}><EarlyFeedback /></FormModal>
    </ConfigProvider>,
  );
  const copy = await screen.findByRole("button", { name: "复制请求编号" });
  await waitFor(() => expect(document.activeElement).toBe(copy));
  // 等“已打开”的通知过去，焦点仍在按钮上
  await new Promise((r) => setTimeout(r, 300));
  expect(document.activeElement).toBe(copy);
});

it("未收到入场动画结束回调时（motion 开启），从关闭切换为打开仍把焦点落到首个可填字段", async () => {
  function Demo() {
    const [visible, setVisible] = useState(false);
    return (
      <ConfigProvider button={{ autoInsertSpace: false }}>
        <button type="button" onClick={() => setVisible(true)}>打开表单</button>
        <FormModal open={visible} title="新建项" onClose={() => setVisible(false)} onSubmit={() => setVisible(false)}>
          <Form layout="vertical">
            <Form.Item label="名称"><Input aria-label="名称" /></Form.Item>
          </Form>
        </FormModal>
      </ConfigProvider>
    );
  }
  render(<Demo />);
  const trigger = screen.getByRole("button", { name: "打开表单" });
  trigger.focus();
  fireEvent.click(trigger);
  const input = await screen.findByLabelText("名称");
  await waitFor(() => expect(document.activeElement).toBe(input));
});

it("关闭后再次重开仍把焦点落到首个可填字段", async () => {
  function Demo() {
    const [visible, setVisible] = useState(false);
    return (
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <button type="button" onClick={() => setVisible(true)}>打开表单</button>
        <FormModal open={visible} title="新建项" onClose={() => setVisible(false)} onSubmit={() => setVisible(false)}>
          <Form layout="vertical">
            <Form.Item label="名称"><Input aria-label="名称" /></Form.Item>
          </Form>
        </FormModal>
      </ConfigProvider>
    );
  }
  render(<Demo />);
  const trigger = screen.getByRole("button", { name: "打开表单" });
  trigger.focus();
  fireEvent.click(trigger);
  const input = await screen.findByLabelText("名称");
  await waitFor(() => expect(document.activeElement).toBe(input));

  fireEvent.click(screen.getByRole("button", { name: "取消" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  fireEvent.click(trigger);
  const inputAgain = await screen.findByLabelText("名称");
  await waitFor(() => expect(document.activeElement).toBe(inputAgain));
});
