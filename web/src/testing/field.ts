/** 按表单字段名取它的输入控件。字段的 id 每张表单各不相同，测试一律用字段名找。 */
export function fieldEl<T extends HTMLElement = HTMLInputElement>(name: string, root: ParentNode = document): T | null {
  const item = Array.from(root.querySelectorAll<HTMLElement>("[data-form-field]")).find((el) => el.dataset.formField === name);
  return (item?.querySelector<HTMLElement>('input:not([type="hidden"]):not([aria-hidden="true"]), textarea, [role="switch"], [role="checkbox"], button') ?? null) as T | null;
}
