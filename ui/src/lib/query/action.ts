// 写操作（DESIGN.md 8.4）：成功给浮层提示并刷新相关列表；失败时表单里的错误显示在表单底部，行内操作的错误用浮层提示。
import { useId } from "react";
import { App, type FormInstance } from "antd";
import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query";
import { applyFormFieldErrors, isApiError, type FieldNameMapper } from "@/lib/request/errors";
import { msg } from "@/i18n";
import { internalError } from "@/foundation";

export interface ActionOptions<V, R, F = unknown> {
  /** 成功提示；不给则不提示 */
  success?: string | ((result: R, vars: V) => string);
  /** 成功后失效的查询键（前缀匹配） */
  invalidate?: readonly QueryKey[] | ((result: R, vars: V) => readonly QueryKey[]);
  onSuccess?: (result: R, vars: V) => void;
  /** 可选：表单实例。收到后端 422/400 details.fields 时自动标到对应输入框下并滚动聚焦首个出错字段（G05）。 */
  form?: FormInstance<F>;
  /** 可选：后端字段路径到表单 Form.Item name 的映射（G05）。 */
  fieldMap?: FieldNameMapper;
  /** 失败时是否弹浮层提示。表单把错误显示在自己的底部，传 false */
  errorToast?: boolean;
}

export function useAction<V = void, R = unknown, F = unknown>(fn: (vars: V) => Promise<R>, opts: ActionOptions<V, R, F> = {}) {
  const qc = useQueryClient();
  const { message } = App.useApp();
  const errorKey = useId();
  return useMutation<R, unknown, V>({
    mutationFn: fn,
    onSuccess: async (result, vars) => {
      const keys = typeof opts.invalidate === "function" ? opts.invalidate(result, vars) : opts.invalidate ?? [];
      await Promise.all(keys.map((queryKey) => qc.invalidateQueries({ queryKey })));
      const text = typeof opts.success === "function" ? opts.success(result, vars) : opts.success;
      if (text) void message.success(text);
      opts.onSuccess?.(result, vars);
    },
    onError: (e) => {
      const failure = internalError(e);
      if (opts.form && !failure) {
        const res = applyFormFieldErrors(
          (fields) => opts.form!.setFields(fields as Parameters<FormInstance<F>["setFields"]>[0]),
          e,
          { fieldMap: opts.fieldMap },
        );
        if (res.firstField && typeof opts.form.scrollToField === "function") {
          const target =
            typeof opts.form.getFieldInstance === "function"
              ? res.fields.find((name) => opts.form!.getFieldInstance(name as never) != null) ?? res.firstField
              : res.firstField;
          try {
            opts.form.scrollToField(target as Parameters<FormInstance<F>["scrollToField"]>[0], {
              focus: true,
              block: "center",
            });
          } catch {
            // 忽略无布局测试环境或字段尚未挂载时的滚动异常，保留字段错误绑定。
          }
        }
      }
      if (opts.errorToast === false) return;
      const content = failure?.content ?? failure?.text ?? errorText(e);
      void message.error({ key: errorKey, content, duration: failure?.content ? 8 : 5 });
    },
  });
}

/** 表单继续接收字符串。内部错误只使用校验过的请求编号。 */
export function errorText(e: unknown): string {
  const failure = internalError(e);
  if (failure) return failure.text;
  if (isApiError(e) || e instanceof Error) return e.message;
  return msg.common.errors.operationFailed(0);
}
