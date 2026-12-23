import M from "./treeMessages.json";

export interface TreePage<T> {
  items: T[];
  total: number;
  nextCursor?: string;
}

// A visible parent and its children may be on different pages. Never expose a
// partial tree, and never treat a failed or changed page as an empty result.
export async function loadTreePages<T extends { id: string }>(
  read: (cursor?: string) => Promise<TreePage<T>>,
): Promise<{ items: T[] }> {
  const all = new Map<string, T>();
  const cursors = new Set<string>();
  let cursor: string | undefined;
  let expected: number | undefined;
  do {
    const page = await read(cursor);
    expected ??= page.total;
    if (!Number.isSafeInteger(expected) || page.total !== expected || !Array.isArray(page.items)) throw new Error(M.changed);
    for (const item of page.items) {
      if (!item.id || all.has(item.id)) throw new Error(M.changed);
      all.set(item.id, item);
    }
    cursor = page.nextCursor;
    if (cursor) {
      if (!page.items.length || all.size >= expected || cursors.has(cursor)) throw new Error(M.changed);
      cursors.add(cursor);
    }
  } while (cursor);
  if (all.size !== expected) throw new Error(M.changed);
  return { items: [...all.values()] };
}
