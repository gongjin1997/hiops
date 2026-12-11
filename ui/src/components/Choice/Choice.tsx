// 选项卡片与选择标签（DESIGN.md 5.4）。
import { useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Checkbox, Input } from "antd";
import { Check, Search } from "lucide-react";
import { msg } from "@/i18n";
import s from "./choice.module.css";

export interface OptionCard {
  value: string;
  title: ReactNode;
  description?: ReactNode;
  disabled?: boolean;
}

/** 选项卡片：2–6 个需要一句解释、决定后面流程的互斥选项。radiogroup 语义，方向键移动选择。 */
export function OptionCards({ options, value, onChange, columns = 3, label }: { options: OptionCard[]; value?: string; onChange: (v: string) => void; columns?: number; label: string }) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const onKeyDown = (e: KeyboardEvent, i: number) => {
    const dir = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    if (!dir) return;
    e.preventDefault();
    for (let step = 1; step <= options.length; step += 1) {
      const j = (i + dir * step + options.length) % options.length;
      const o = options[j];
      if (o && !o.disabled) {
        refs.current[j]?.focus();
        onChange(o.value);
        return;
      }
    }
  };
  const checkedIndex = Math.max(0, options.findIndex((o) => o.value === value));
  return (
    <div className={s.cards} role="radiogroup" aria-label={label} style={{ ["--cols" as string]: columns }}>
      {options.map((o, i) => {
        const on = o.value === value;
        return (
          <button
            key={o.value}
            ref={(el) => { refs.current[i] = el; }}
            type="button"
            role="radio"
            aria-checked={on}
            tabIndex={i === checkedIndex ? 0 : -1}
            disabled={o.disabled}
            className={[s.card, on ? s.on : ""].join(" ")}
            onClick={() => onChange(o.value)}
            onKeyDown={(e) => onKeyDown(e, i)}
          >
            <span className={s.t}>{o.title}</span>
            {o.description && <span className={s.d}>{o.description}</span>}
            {on && (
              <span className={s.tick} aria-hidden>
                <Check size={12} strokeWidth={3} />
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
}

export interface ChipOption {
  value: string;
  label: ReactNode;
  disabled?: boolean;
  group?: string;
}

/** 选择标签：从一批同类对象里多选（场景确认里的服务）。按组排列时，组名左侧是控制整组的三态复选框。 */
export function ChipSelect({ options, value, onChange, groups, label, searchable }: {
  options: ChipOption[];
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
  const toggle = (v: string) => onChange(selected.has(v) ? value.filter((x) => x !== v) : [...value, v]);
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
  const renderChips = (list: ChipOption[]) => (
    <div className={s.chips}>
      {list.map((o) => {
        const on = selected.has(o.value);
        return (
          <button key={o.value} type="button" role="checkbox" aria-checked={on} disabled={o.disabled} className={[s.chip, on ? s.chipOn : ""].join(" ")} onClick={() => toggle(o.value)}>
            {on && <Check size={14} strokeWidth={2.6} aria-hidden className={s.chipTick} />}
            {o.label}
          </button>
        );
      })}
    </div>
  );
  return (
    <div role="group" aria-label={label}>
      <div className={s.chipsHead}>
        <Checkbox checked={allOn} indeterminate={!allOn && someOn} onChange={(e) => setMany(enabled.map((o) => o.value), e.target.checked)}>
          {msg.common.selectAll}
        </Checkbox>
        <span className={s.chipsCount}>{msg.common.selectedOf(value.length, enabled.length)}</span>
        {(searchable ?? options.length > 20) && (
          <Input size="small" style={{ width: 200, marginLeft: "auto" }} prefix={<Search size={14} aria-hidden />} allowClear value={q}
            onChange={(e) => setQ(e.target.value)} placeholder={msg.common.search} aria-label={msg.common.search} />
        )}
      </div>
      {groups
        ? groups.map((g) => {
            const list = shown.filter((o) => o.group === g);
            if (!list.length) return null;
            const en = list.filter((o) => !o.disabled);
            const gAll = en.length > 0 && en.every((o) => selected.has(o.value));
            const gSome = en.some((o) => selected.has(o.value));
            return (
              <div key={g} className={s.group}>
                <div className={s.groupHead}>
                  <Checkbox checked={gAll} indeterminate={!gAll && gSome} disabled={!en.length} onChange={(e) => setMany(en.map((o) => o.value), e.target.checked)}>
                    {g}
                  </Checkbox>
                </div>
                {renderChips(list)}
              </div>
            );
          })
        : renderChips(shown)}
    </div>
  );
}
