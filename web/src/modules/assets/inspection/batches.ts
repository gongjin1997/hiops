export const batchSize = 32

// 传输层负责核对环境、目标与回执。调度层只处理已核对的一批。
// 没有自动重试。离开、切换或授权变化后，迟回不能推进下一批或更新界面。
export async function runBatches<T, R>(
  targets: readonly T[],
  current: () => boolean,
  read: (batch: T[]) => Promise<R>,
  receive: (batch: T[], result: R) => void,
) {
  for (let start = 0; start < targets.length; start += batchSize) {
    if (!current()) return
    const batch = targets.slice(start, start + batchSize)
    const result = await read(batch)
    if (!current()) return
    receive(batch, result)
  }
}
