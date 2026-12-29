/** 从没有下游的节点逐层移除。不存在的引用由表单单独报告。 */
export function hasDependencyCycle<T extends { key: string }>(
  nodes: readonly T[],
  dependencies: (node: T) => readonly string[] | undefined,
): boolean {
  const graph = new Map(nodes.map((node) => [node.key, dependencies(node) ?? []]))
  const counts = new Map<string, number>()
  for (const refs of graph.values()) {
    for (const key of refs) counts.set(key, (counts.get(key) ?? 0) + 1)
  }
  const leaves = Array.from(graph.keys()).filter((key) => !counts.has(key))
  for (const key of leaves) {
    for (const ref of graph.get(key)!) {
      const left = counts.get(ref)! - 1
      counts.set(ref, left)
      if (!left && graph.has(ref)) leaves.push(ref)
    }
  }
  return leaves.length !== graph.size
}
