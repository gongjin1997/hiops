// 密码规则（DESIGN.md「输入与选择」、页面设计「首次改密」）：新密码框下列出三条规则，边输边判，满足的一条变成成功色的勾。
// 规则与服务端一致：12–128 个字符；大写字母、小写字母、数字、符号中至少三类；不能与最近 5 次相同（保存时由服务端检查）。
import { Check, Circle } from 'lucide-react'
import { msg } from '@/i18n'
import s from './password.module.css'

export function passwordChecks(v: string) {
  const chars = [...v]
  const classes = [/\p{Lu}/u, /\p{Ll}/u, /\p{Nd}/u, /[^\p{Lu}\p{Ll}\p{Nd}\s]/u].filter((re) =>
    re.test(v),
  ).length
  return {
    length: chars.length >= 12 && chars.length <= 128 && v.trim() !== '',
    classes: classes >= 3,
    count: chars.length,
  }
}

export const passwordValid = (v: string): boolean => {
  const c = passwordChecks(v)
  return c.length && c.classes
}

export function PasswordRules({ value, id }: { value: string; id?: string }) {
  const c = passwordChecks(value)
  const P = msg.common.password
  const rows = [
    { key: 'length', ok: c.length, text: P.ruleLength(c.count) },
    { key: 'classes', ok: c.classes, text: P.ruleClasses },
    { key: 'history', ok: false, text: P.ruleHistory, pending: true },
  ]
  return (
    <ul className={s.rules} id={id} aria-live="polite">
      {rows.map((r) => (
        <li key={r.key} className={r.ok ? s.ok : undefined}>
          {r.ok ? (
            <Check size={14} aria-hidden />
          ) : (
            <Circle size={12} aria-hidden className={s.dot} />
          )}
          <span>{r.text}</span>
          <span className="sr-only">{r.ok ? P.met : r.pending ? P.checkedOnSave : P.notMet}</span>
        </li>
      ))}
    </ul>
  )
}
