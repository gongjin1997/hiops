// 密码规则：边输边看满足了哪几条。和 internal/core/account.go 的 checkPassword 一致。
import { Check, Circle } from "lucide-react";
import s from "./password.module.css";

function checks(v: string) {
  const classes = [/\p{Lu}/u, /\p{Ll}/u, /\p{Nd}/u, /[^\p{Lu}\p{Ll}\p{Nd}]/u].filter((re) => re.test(v)).length;
  return [
    { ok: [...v].length >= 10, text: "至少 10 位" },
    { ok: classes >= 3, text: "大写字母、小写字母、数字、符号里至少有三种" },
  ];
}

export const passwordValid = (v: string): boolean => checks(v).every((c) => c.ok);

export function PasswordRules({ value }: { value: string }) {
  return (
    <ul className={s.rules} aria-live="polite">
      {checks(value).map((c) => (
        <li key={c.text} className={c.ok ? s.ok : undefined}>
          {c.ok ? <Check size={14} aria-label="已满足" /> : <Circle size={12} aria-label="还没满足" className={s.dot} />}
          {c.text}
        </li>
      ))}
    </ul>
  );
}
