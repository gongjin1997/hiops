// 表格的本机偏好（DESIGN.md 5.6）：每张表按 id 存列的显示、顺序和行高。只是界面偏好，不影响查询的数据。
import { useCallback, useState } from "react";
import { clearPref, readPref, writePref } from "@/lib/prefs";

export type Density = "compact" | "default" | "loose";
export const DENSITIES: readonly Density[] = ["compact", "default", "loose"];

export interface TablePrefs {
  /** 用户改过显示与否的列：true 显示、false 隐藏；没改过的按列定义（defaultHidden）走 */
  columns?: Record<string, boolean>;
  /** 用户拖动后的列顺序（列 key）；新增的列按代码里的位置插入 */
  order?: string[];
  density?: Density;
}

const prefKey = (id: string) => `table.${id}`;

function sanitize(raw: unknown): TablePrefs {
  if (!raw || typeof raw !== "object") return {};
  const v = raw as Record<string, unknown>;
  const out: TablePrefs = {};
  if (v.columns && typeof v.columns === "object") {
    const columns: Record<string, boolean> = {};
    for (const [k, shown] of Object.entries(v.columns as Record<string, unknown>)) if (typeof shown === "boolean") columns[k] = shown;
    out.columns = columns;
  }
  if (Array.isArray(v.order)) out.order = v.order.filter((k): k is string => typeof k === "string");
  if (typeof v.density === "string" && (DENSITIES as readonly string[]).includes(v.density)) out.density = v.density as Density;
  return out;
}

/** 读写一张表的偏好。没有 id 的表（详情里的子表、抽屉里的选择表）不存偏好，也不显示设置入口。 */
export function useTablePrefs(id: string | undefined) {
  const [prefs, setPrefs] = useState<TablePrefs>(() => (id ? sanitize(readPref<unknown>(prefKey(id), {})) : {}));
  const update = useCallback(
    (patch: Partial<TablePrefs>) => {
      setPrefs((prev) => {
        const next = { ...prev, ...patch };
        if (id) writePref(prefKey(id), next);
        return next;
      });
    },
    [id],
  );
  const resetColumns = useCallback(() => {
    setPrefs((prev) => {
      const next: TablePrefs = { density: prev.density };
      if (id) {
        if (next.density) writePref(prefKey(id), next);
        else clearPref(prefKey(id));
      }
      return next;
    });
  }, [id]);
  return { prefs, update, resetColumns };
}
