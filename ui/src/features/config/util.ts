// 配置管理分组内部的小工具：权限、删除确认的级别、代码语言。
import { useCallback, type ReactNode } from "react";
import { useConfirm } from "@/components/Overlay/Confirm";
import { usePermissions } from "@/lib/auth";
import { normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import type { CodeLanguage } from "@/components/Code/Code";

/** 当前环境与本人在其中的权限项。 */
export function useEnvAccess() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  return { env, can: (perm: string) => perms.has(perm), loading: perms.loading };
}

/**
 * 删除确认（DESIGN.md 8.3）：非生产环境的单个对象是 L2（确认框写明对象和后果）；
 * 生产环境里的业务对象是 L3，要输入名称确认。
 */
export function useDeleteConfirm() {
  const confirm = useConfirm();
  const { env } = useCurrentEnvironment();
  const production = normalizeEnvClass(env?.class) === "production";
  return useCallback(
    (o: { title: ReactNode; content: ReactNode; name: string; okText: ReactNode; onOk: () => Promise<unknown> }) =>
      confirm({ title: o.title, content: o.content, okText: o.okText, danger: true, typeToConfirm: production ? o.name : undefined, onOk: o.onOk }),
    [confirm, production],
  );
}

/** 按文件名（或数据 ID）的后缀选高亮语言。 */
export function languageOf(name: string): CodeLanguage {
  const n = name.toLowerCase();
  if (n.endsWith(".yaml") || n.endsWith(".yml")) return "yaml";
  if (n.endsWith(".json")) return "json";
  if (n.endsWith(".sh")) return "shell";
  if (n.endsWith(".py")) return "python";
  if (n.endsWith(".sql")) return "sql";
  return "text";
}

/** 去掉按条件不出现的项（列、操作）：compact<Column<Row>>([..., canWrite && {...}])。 */
export const compact = <T>(xs: (T | false | null | undefined)[]): T[] => xs.filter(Boolean) as T[];
