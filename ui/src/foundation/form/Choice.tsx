// 选项卡片与勾选列表（DESIGN.md 5.3）：都用组件库的 Radio、Checkbox，只是排成卡片或分组。
import { useMemo, useState, type ReactNode } from "react";
import { Checkbox, Flex, Input, Radio, Typography } from "antd";
import { Search } from "lucide-react";
import { msg } from "@/i18n";
import s from "./choice.module.css";

export interface OptionCard {
  value: string;
  title: ReactNode;
  description?: ReactNode;
  disabled?: boolean;
}

/** 选项卡片：2–6 个需要一句解释、决定后面流程的互斥选项（组件库 Radio，方向键移动选择）。 */
export function OptionCards({ options, value, onChange, columns = 3, label }: { options: OptionCard[]; value?: string; onChange: (v: string) => void; columns?: 1 | 2 | 3; label: string }) {
  return (
    <Radio.Group value={value} onChange={(e) => onChange(e.target.value as string)} aria-label={label} className={columns === 1 ? s.cards1 : columns === 2 ? s.cards2 : s.cards3}>
      {options.map((o) => (
        <Radio key={o.value} value={o.value} disabled={o.disabled} className={[s.card, o.value === value ? s.on : "", o.disabled ? s.off : ""].join(" ")}>
          <span className={s.title}>{o.title}</span>
          {o.description && <span className={s.desc}>{o.description}</span>}
        </Radio>
      ))}
    </Radio.Group>
  );
}

export interface CheckOption {
  value: string;
  label: ReactNode;
  disabled?: boolean;
  group?: string;
}

/** 勾选列表：从一批同类对象里多选（场景确认里的服务）。顶部全选和计数；按组排列时，组名是控制整组的三态复选框。 */
export function CheckList({ options, value, onChange, groups, label, searchable }: {
  options: CheckOption[];
  value: string[];
  onChange: (v: string[]) => void;
  groups?: string[];
  label: string;
  searchable?: boolean;
}) {
  const [q, setQ] = useState("");
  const selected = new Set(value);
  const enabled = options.filter((o) => !o.disabled);
  const shown = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return kw ? options.filter((o) => String(o.value).toLowerCase().includes(kw) || String(o.label).toLowerCase().includes(kw)) : options;
  }, [options, q]);
  const toggle = (v: string, on: boolean) => onChange(on ? [...value, v] : value.filter((x) => x !== v));
  const setMany = (vals: string[], on: boolean) => {
    const next = new Set(value);
    for (const v of vals) {
      if (on) next.add(v);
      else next.delete(v);
    }
    onChange([...next]);
  };
  const allOn = enabled.length > 0 && enabled.every((o) => selected.has(o.value));
  const someOn = enabled.some((o) => selected.has(o.value));
  const renderItems = (list: CheckOption[]) => (
    <Flex wrap gap="8px 24px">
      {list.map((o) => (
        <Checkbox key={o.value} checked={selected.has(o.value)} disabled={o.disabled} onChange={(e) => toggle(o.value, e.target.checked)}>
          {o.label}
        </Checkbox>
      ))}
    </Flex>
  );
  return (
    <Flex vertical gap={12} role="group" aria-label={label}>
      <Flex align="center" gap={12}>
        <Checkbox checked={allOn} indeterminate={!allOn && someOn} onChange={(e) => setMany(enabled.map((o) => o.value), e.target.checked)}>
          {msg.common.selectAll}
        </Checkbox>
        <Typography.Text type="secondary" className="hi-num">{msg.common.selectedOf(value.length, enabled.length)}</Typography.Text>
        {(searchable ?? options.length > 20) && (
          <Input size="small" className={s.search} prefix={<Search size={14} aria-hidden />} allowClear value={q}
            onChange={(e) => setQ(e.target.value)} placeholder={msg.common.search} aria-label={msg.common.search} />
        )}
      </Flex>
      {groups
        ? groups.map((g) => {
            const list = shown.filter((o) => o.group === g);
            if (!list.length) return null;
            const en = list.filter((o) => !o.disabled);
            const gAll = en.length > 0 && en.every((o) => selected.has(o.value));
            const gSome = en.some((o) => selected.has(o.value));
            return (
              <Flex key={g} vertical gap={8}>
                <Checkbox checked={gAll} indeterminate={!gAll && gSome} disabled={!en.length} onChange={(e) => setMany(en.map((o) => o.value), e.target.checked)}>
                  <Typography.Text strong>{g}</Typography.Text>
                </Checkbox>
                <div className={s.groupItems}>{renderItems(list)}</div>
              </Flex>
            );
          })
        : renderItems(shown)}
    </Flex>
  );
}
