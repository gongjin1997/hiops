import { msg } from "@/i18n";
import type { FieldError } from "@/lib/request/errors";
import { formatSpecQuantity, specParts } from "./util";
import L from "./planMessages.json";

const P = msg.delivery.params;
export const quantities = [
  { name: "cpuApplyAmt", unit: "cpuApplyUnit", label: P.specCpuApply, initial: "m", keys: ["cpuApply", "cpuRequest", "cpu"] },
  { name: "cpuLimitAmt", unit: "cpuLimitUnit", label: P.specCpuLimit, initial: "core", keys: ["cpuLimit"] },
  { name: "memApplyAmt", unit: "memApplyUnit", label: P.specMemApply, initial: "Gi", keys: ["memoryApply", "memoryRequest", "memory"] },
  { name: "memLimitAmt", unit: "memLimitUnit", label: P.specMemLimit, initial: "Gi", keys: ["memoryLimit"] },
] as const;
type Quantity = typeof quantities[number];
type Spec = Record<string, string>;
export type SpecValues = Record<Quantity["name"], string | null> & Record<Quantity["unit"], string>;
export type SpecErrors = Partial<Record<Quantity["name"], string[]>>;

// 与站点保存校验一致，按优先级选第一个非空字段。原键、数值文本及其余扩展字段留在原对象中。
function activeKey(spec: Spec, field: Quantity) {
  return field.keys.find(key => spec[key]?.trim()) ?? field.keys[0];
}

export function readSpec(spec: Spec) {
  const values = {} as SpecValues;
  for (const f of quantities) {
    const { amount, unit } = specParts(spec[activeKey(spec, f)], f.initial);
    values[f.name] = amount;
    values[f.unit] = unit;
  }
  return values;
}

function validate(amount: string, unit: string, field: Quantity) {
  if (/^-|^0+(?:\.0*)?$/.test(amount)) return L.notPositive;
  if (unit === "m" && !/^[1-9]\d*$/.test(amount)) return L.integer;
  const units = field.initial === "Gi" ? ["Mi", "Gi"] : ["m", "core"];
  if (!units.includes(unit) || !/^(?:[1-9]\d*(?:\.\d+)?|0\.\d+)$/.test(amount) ||
      formatSpecQuantity(amount, unit).length > 64) return L.invalidQuantity;
}

export function writeSpec(original: Spec, values: SpecValues) {
  const initial = readSpec(original);
  const spec = { ...original };
  const errors: SpecErrors = {};
  const clear: string[] = [];
  let changed = false;
  for (const f of quantities) {
    const amount = values[f.name] ?? "";
    const unit = values[f.unit];
    if (amount) {
      const issue = validate(amount, unit, f);
      if (issue) { errors[f.name] = [issue]; continue; }
    }
    if (amount === (initial[f.name] ?? "") && (!amount || unit === initial[f.unit])) continue;
    changed = true;
    if (amount === "") {
      // 仅删除生效键会使旧的申请值重新生效。涉及多个非空键时先在抽屉内确认。
      if (f.keys.filter(k => original[k]?.trim()).length > 1) clear.push(f.label);
      for (const k of f.keys) delete spec[k];
    } else {
      spec[activeKey(original, f)] = formatSpecQuantity(amount, unit);
    }
  }
  return { spec, errors, clear, changed };
}

export function specErrors(fields: FieldError[]) {
  const errors: SpecErrors = {};
  const other: string[] = [];
  for (const { field, message } of fields) {
    const key = /^bindings\[0\]\.spec\.([a-zA-Z]+)$/.exec(field)?.[1];
    const f = quantities.find(q => q.keys.some(k => k === key));
    if (!f) { other.push(message); continue; }
    const text = key === f.keys[0] ? message : L.legacy + " " + key + msg.common.titleSep + message;
    (errors[f.name] ??= []).push(text);
  }
  return { errors, other };
}
