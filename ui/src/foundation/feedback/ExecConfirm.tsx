// 执行类动作的确认（DESIGN.md 8.3、D24）：在类型为“生产”的环境里，开始执行、重试、回滚、运维命令、文件分发、文件收集、
// 堆栈运维、发布要输入环境名称确认，请求体带 confirmEnvironment（值是环境名称）；后端缺少或不一致返回 422，错误留在确认框里。
// 非生产环境不出现输入框：level 为 confirm 时用普通确认框，为 none 时直接执行。
import { useCallback, type ReactNode } from "react";
import { msg } from "@/i18n";
import { normalizeEnvClass, useCurrentEnvironment } from "@/lib/env";
import { useConfirm } from "./Confirm";

export interface ExecConfirmOptions {
  title: ReactNode;
  /** 一句话写明目标和数量，如“将在 华东生产 的 6 台主机上执行 start-service.sh” */
  content?: ReactNode;
  okText: ReactNode;
  danger?: boolean;
  /** 非生产环境的确认方式，默认 confirm */
  level?: "none" | "confirm";
  /** 执行；生产环境传入环境名称，其余传 undefined（不要把字段放进请求体） */
  run: (confirmEnvironment: string | undefined) => Promise<unknown>;
}

/** 返回一个函数：按当前环境的类型决定怎么确认，确认后执行。返回值表示是否执行了。 */
export function useExecConfirm() {
  const confirm = useConfirm();
  const { env } = useCurrentEnvironment();
  return useCallback(
    async (o: ExecConfirmOptions): Promise<boolean> => {
      const production = !!env && normalizeEnvClass(env.class) === "production";
      if (!production && o.level === "none") {
        await o.run(undefined);
        return true;
      }
      return confirm({
        title: o.title,
        content: o.content,
        okText: o.okText,
        danger: o.danger,
        warning: production && !o.danger,
        typeToConfirm: production ? env.name : undefined,
        typeKind: production ? "environment" : undefined,
        productionLabel: production ? msg.common.productionTarget(env.name) : undefined,
        onOk: () => o.run(production ? env.name : undefined),
      });
    },
    [confirm, env],
  );
}

/** 把确认得到的环境名称放进请求体：非生产不带这个字段（后端严格解码，未知字段会被拒）。 */
export const withConfirm = <T extends object>(body: T, confirmEnvironment: string | undefined): T & { confirmEnvironment?: string } =>
  confirmEnvironment ? { ...body, confirmEnvironment } : body;
