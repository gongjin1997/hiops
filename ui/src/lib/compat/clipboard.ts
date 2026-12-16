// 复制到剪贴板。navigator.clipboard 只在安全上下文（HTTPS、localhost）里可用，
// 平台常按内网 IP 用 HTTP 访问，所以失败时退回 execCommand("copy")。返回是否复制成功。
// 业务代码不直接用 navigator.clipboard（scripts/check-compat.mjs 检查）。

function execCopy(text: string): boolean {
  let copied = false;
  const onCopy = (event: ClipboardEvent) => {
    event.stopPropagation();
    event.preventDefault();
    event.clipboardData?.setData("text/plain", text);
    copied = true;
  };
  document.addEventListener("copy", onCopy, { capture: true });
  try {
    if (typeof document.execCommand !== "function" || !document.execCommand("copy")) copied = false;
  } catch {
    copied = false;
  } finally {
    document.removeEventListener("copy", onCopy, { capture: true });
  }
  return copied;
}

export async function copyText(text: string): Promise<boolean> {
  // 非安全上下文里 navigator.clipboard 不存在，直接走旧接口
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 没有权限或页面不在前台：退回旧接口
    }
  }
  return typeof document !== "undefined" && execCopy(text);
}
