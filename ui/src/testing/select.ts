import { waitFor } from "@testing-library/react";

// 远程下拉（RemoteSelect）的候选：搜索词会在名称里加粗，文字被拆成几段；按选项上的整段名称（title）找。
export function queryOption(label: string): HTMLElement | null {
  const options = document.querySelectorAll<HTMLElement>(".ant-select-item-option");
  return Array.from(options).find(el => el.title === label) ?? null;
}

export async function findOption(label: string): Promise<HTMLElement> {
  let found: HTMLElement | null = null;
  await waitFor(() => {
    found = queryOption(label);
    if (!found) throw new Error("没有找到候选：" + label);
  });
  return found!;
}
