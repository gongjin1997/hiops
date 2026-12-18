import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App, Button, ConfigProvider, Form, Input } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiError, applyFormFieldErrors, type FieldNameMapper } from "@/lib/request/errors";
import { useAction } from "../action";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("G05 applyFormFieldErrors 与 useAction 字段定位聚焦", () => {
  it("支持 fieldMap 记录与函数映射、去重同字段提示并返回首个字段路径", () => {
    const err = new ApiError(422, "新密码不符合策略", "VALIDATION_FAILED", {
      field: "new",
      fields: [
        { field: "new", message: "新密码不符合策略" },
        { field: "config.issuer", message: "签发者地址无效" },
        { field: "bindings[0].targetEnvironment", message: "目标环境无效" },
      ],
    });
    let captured: Array<{ name: (string | number)[]; errors: string[] }> = [];
    const res = applyFormFieldErrors(
      (fields) => {
        captured = fields;
      },
      err,
      {
        fieldMap: (f) => {
          if (f === "new") return "next";
          if (f.startsWith("config.")) return f.slice("config.".length);
          const m = /^bindings\[\d+\]\.(.+)$/.exec(f);
          if (m) return m[1];
          return undefined;
        },
      },
    );
    expect(res.applied).toBe(3);
    expect(res.firstField).toEqual(["next"]);
    expect(res.fields).toEqual([["next"], ["issuer"], ["targetEnvironment"]]);
    expect(captured).toEqual([
      { name: ["next"], errors: ["新密码不符合策略"] },
      { name: ["issuer"], errors: ["签发者地址无效"] },
      { name: ["targetEnvironment"], errors: ["目标环境无效"] },
    ]);
  });

  function mountForm(
    fn: (v: { name: string; next: string }) => Promise<unknown>,
    fieldMap?: FieldNameMapper,
  ) {
    let scrollSpy!: ReturnType<typeof vi.spyOn>;
    function Demo() {
      const [form] = Form.useForm<{ name: string; next: string }>();
      if (!scrollSpy) {
        scrollSpy = vi.spyOn(form, "scrollToField").mockImplementation(() => {});
      }
      const save = useAction(fn, { form, fieldMap, errorToast: false });
      return (
        <Form form={form} layout="vertical" onFinish={(v) => save.mutate(v)}>
          <Form.Item name="name" label="名称">
            <Input />
          </Form.Item>
          <Form.Item name="next" label="新口令">
            <Input />
          </Form.Item>
          <Button type="primary" htmlType="submit">
            提交
          </Button>
        </Form>
      );
    }
    const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
    render(
      <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
        <App>
          <QueryClientProvider client={qc}>
            <Demo />
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );
    return { getScrollSpy: () => scrollSpy };
  }

  it("422 字段错误通过 fieldMap 标到对应输入框下、聚焦首个已挂载字段并保留草稿", async () => {
    const submit = vi.fn().mockRejectedValue(
      new ApiError(422, "字段校验失败", "VALIDATION_FAILED", {
        fields: [
          { field: "unmountedRevision", message: "版本参数异常" },
          { field: "new", message: "口令长度至少 12 位" },
        ],
      }),
    );
    const { getScrollSpy } = mountForm(submit, { new: "next" });

    const nameInput = screen.getByLabelText("名称") as HTMLInputElement;
    const nextInput = screen.getByLabelText("新口令") as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "保留草稿名称" } });
    fireEvent.change(nextInput, { target: { value: "short" } });
    fireEvent.click(screen.getByRole("button", { name: "提交" }));

    await screen.findByText("口令长度至少 12 位");
    expect(submit).toHaveBeenCalledTimes(1);
    expect(getScrollSpy()).toHaveBeenCalledWith(["next"], { focus: true, block: "center" });
    expect(nameInput.value).toBe("保留草稿名称");
    expect(nextInput.value).toBe("short");
  });

  it("500 内部错误与无字段错误的 403 不触发字段滚动定位", async () => {
    const submit500 = vi.fn().mockRejectedValue(
      new ApiError(500, "内部错误", "INTERNAL_ERROR", { requestId: "req_123", field: "name" }),
    );
    const { getScrollSpy } = mountForm(submit500);
    fireEvent.click(screen.getByRole("button", { name: "提交" }));
    await waitFor(() => expect(submit500).toHaveBeenCalledTimes(1));
    expect(getScrollSpy()).not.toHaveBeenCalled();
  });

  it("提交期 disabled={isPending} 的表单在 422 恢复可编辑后真实聚焦出错输入框并保留草稿", async () => {
    let rejectReq!: (reason?: unknown) => void;
    const pending = new Promise((_, rej) => {
      rejectReq = rej;
    });
    const submit = vi.fn((_: { name: string; next: string }) => pending);
    function DisabledDuringSubmitForm() {
      const [form] = Form.useForm<{ name: string; next: string }>();
      const save = useAction(submit, { form, errorToast: false });
      return (
        <Form form={form} layout="vertical" disabled={save.isPending} onFinish={(v) => save.mutate(v)}>
          <Form.Item name="name" label="发布名称">
            <Input />
          </Form.Item>
          <Form.Item name="next" label="备注">
            <Input />
          </Form.Item>
          <Button type="primary" htmlType="submit">
            提交
          </Button>
        </Form>
      );
    }
    const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
    render(
      <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
        <App>
          <QueryClientProvider client={qc}>
            <DisabledDuringSubmitForm />
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );

    const nameInput = screen.getByLabelText("发布名称") as HTMLInputElement;
    const noteInput = screen.getByLabelText("备注") as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "超长名称草稿" } });
    fireEvent.change(noteInput, { target: { value: "保留备注" } });
    const submitBtn = screen.getByRole("button", { name: "提交" });
    submitBtn.focus();
    fireEvent.click(submitBtn);

    await waitFor(() => expect(nameInput.disabled).toBe(true));
    rejectReq(
      new ApiError(422, "字段校验失败", "VALIDATION_FAILED", {
        fields: [{ field: "name", message: "请填写发布名称（不超过 160 字节）" }],
      }),
    );

    await screen.findByText("请填写发布名称（不超过 160 字节）");
    await waitFor(() => {
      expect(nameInput.disabled).toBe(false);
      expect(document.activeElement).toBe(nameInput);
    });
    expect(nameInput.value).toBe("超长名称草稿");
    expect(noteInput.value).toBe("保留备注");
  });
});
