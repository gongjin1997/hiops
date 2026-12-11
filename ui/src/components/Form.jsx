// 表单与输入控件（DESIGN.md 5.2–5.7：可见标签、竖排、选填标明、选项卡片与选择标签）。
import React, { useId } from "react";

export function FormField({ label, required = false, optional = false, help, error, children }) {
  const id = useId();
  return (
    <div className="field">
      {label ? (
        <label htmlFor={id}>
          {required ? <span className="req" aria-hidden="true">*</span> : null}
          {label}
          {optional ? <span className="opt">（选填）</span> : null}
        </label>
      ) : null}
      {typeof children === "function" ? children(id) : children}
      {error ? <div className="error" role="alert">{error}</div> : null}
      {help && !error ? <div className="help">{help}</div> : null}
    </div>
  );
}

export function Input({ size = "md", error = false, readOnly = false, disabled = false, suffix, className = "", ...rest }) {
  const cls = [
    "input",
    size !== "md" ? size : "",
    error ? "is-error" : "",
    readOnly ? "is-readonly" : "",
    disabled ? "is-disabled" : "",
    className,
  ].filter(Boolean).join(" ");
  return (
    <div className={cls}>
      <input readOnly={readOnly} disabled={disabled} {...rest} />
      {suffix ? <span className="suffix">{suffix}</span> : null}
    </div>
  );
}

export function Select({ size = "md", error = false, disabled = false, options = [], placeholder, className = "", ...rest }) {
  const cls = [
    "select",
    size !== "md" ? size : "",
    error ? "is-error" : "",
    disabled ? "is-disabled" : "",
    className,
  ].filter(Boolean).join(" ");
  return (
    <div className={cls}>
      <select disabled={disabled} {...rest}>
        {placeholder ? <option value="">{placeholder}</option> : null}
        {options.map((opt) => (
          <option key={opt.value} value={opt.value} disabled={opt.disabled}>
            {opt.label}
          </option>
        ))}
      </select>
    </div>
  );
}

export function TextArea({ error = false, disabled = false, className = "", ...rest }) {
  const cls = ["textarea", error ? "is-error" : "", disabled ? "is-disabled" : "", className].filter(Boolean).join(" ");
  return (
    <div className={cls}>
      <textarea disabled={disabled} {...rest} />
    </div>
  );
}

export function Switch({ checked, onChange, label, disabled = false }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={Boolean(checked)}
      disabled={disabled}
      className={`switch-btn ${checked ? "is-on" : ""}`}
      onClick={() => !disabled && onChange(!checked)}
    >
      <span className="track" aria-hidden="true" />
      {label ? <span>{label}</span> : null}
    </button>
  );
}

export function Checkbox({ checked, indeterminate = false, onChange, label, disabled = false }) {
  return (
    <label className="check">
      <input
        type="checkbox"
        checked={Boolean(checked)}
        disabled={disabled}
        ref={(el) => {
          if (el) el.indeterminate = Boolean(indeterminate);
        }}
        onChange={(e) => onChange(e.target.checked)}
      />
      {label ? <span>{label}</span> : null}
    </label>
  );
}

export function OptionCards({ options = [], value, onChange, columns }) {
  return (
    <div
      className="choice"
      role="radiogroup"
      style={columns ? { gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` } : undefined}
    >
      {options.map((opt) => {
        const on = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            role="radio"
            aria-checked={on}
            disabled={opt.disabled}
            className={`opt-card ${on ? "is-on" : ""}`}
            onClick={() => !opt.disabled && onChange(opt.value)}
          >
            <div className="t">{opt.label}</div>
            {opt.desc ? <div className="d">{opt.desc}</div> : null}
          </button>
        );
      })}
    </div>
  );
}

export function ChipSelect({ options = [], values = [], onChange }) {
  const set = new Set(values);
  function toggle(v) {
    const next = new Set(set);
    if (next.has(v)) next.delete(v);
    else next.add(v);
    onChange(Array.from(next));
  }
  return (
    <div className="chips">
      {options.map((opt) => {
        const on = set.has(opt.value);
        return (
          <button
            key={opt.value}
            type="button"
            aria-pressed={on}
            disabled={opt.disabled}
            className={`chip ${on ? "is-on" : ""} ${opt.disabled ? "is-disabled" : ""}`}
            onClick={() => !opt.disabled && toggle(opt.value)}
          >
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}
