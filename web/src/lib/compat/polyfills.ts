// 浏览器基线（DESIGN.md「浏览器基线」）：Chrome、Edge 92 及以上为主，Firefox 尝试支持。
// 这里只补“缺了会直接报错”的接口，在 main.tsx 第一行引入，先于任何业务代码执行。
// 新代码用到基线以上的接口时，要么在这里补，要么换写法；scripts/check-compat.mjs 拦截清单外的接口。

type Signal = AbortSignal & { reason?: unknown }

const abortError = (name: 'AbortError' | 'TimeoutError', text: string): Error => {
  try {
    return new DOMException(text, name)
  } catch {
    const error = new Error(text)
    error.name = name
    return error
  }
}

/** 补齐基线缺的接口；已有原生实现的不动。模块加载时执行一次，测试里可以再调。 */
export function installPolyfills(): void {
  // Object.hasOwn：Chrome 93。
  if (typeof Object.hasOwn !== 'function') {
    Object.defineProperty(Object, 'hasOwn', {
      configurable: true,
      writable: true,
      value: (target: object, key: PropertyKey) =>
        Object.prototype.hasOwnProperty.call(Object(target), key),
    })
  }

  if (typeof AbortSignal === 'function') {
    const proto = AbortSignal.prototype as Signal & { throwIfAborted?: () => void }

    // AbortSignal.prototype.throwIfAborted：Chrome 100。92 还没有 reason，取不到时抛 AbortError。
    if (typeof proto.throwIfAborted !== 'function') {
      Object.defineProperty(proto, 'throwIfAborted', {
        configurable: true,
        writable: true,
        value: function throwIfAborted(this: Signal) {
          if (this.aborted)
            throw this.reason ?? abortError('AbortError', 'signal is aborted without reason')
        },
      })
    }

    const statics = AbortSignal as unknown as {
      timeout?: (ms: number) => AbortSignal
      any?: (signals: AbortSignal[]) => AbortSignal
    }

    // AbortSignal.timeout：Chrome 103。
    if (typeof statics.timeout !== 'function') {
      Object.defineProperty(AbortSignal, 'timeout', {
        configurable: true,
        writable: true,
        value: (ms: number) => {
          const controller = new AbortController()
          setTimeout(() => controller.abort(abortError('TimeoutError', 'signal timed out')), ms)
          return controller.signal
        },
      })
    }

    // AbortSignal.any：Chrome 116。任何一个来源中止，合并后的信号随之中止。
    if (typeof statics.any !== 'function') {
      Object.defineProperty(AbortSignal, 'any', {
        configurable: true,
        writable: true,
        value: (signals: AbortSignal[]) => {
          const controller = new AbortController()
          const onAbort = (source: Signal) => {
            if (controller.signal.aborted) return
            controller.abort(
              source.reason ?? abortError('AbortError', 'signal is aborted without reason'),
            )
          }
          for (const source of signals as Signal[]) {
            if (source.aborted) {
              onAbort(source)
              break
            }
            source.addEventListener('abort', () => onAbort(source), { once: true })
          }
          return controller.signal
        },
      })
    }
  }

  // crypto.randomUUID：只在安全上下文（HTTPS、localhost）里有。平台常按内网 IP 用 HTTP 访问，这里用 getRandomValues 补上。
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.getRandomValues === 'function' &&
    typeof crypto.randomUUID !== 'function'
  ) {
    Object.defineProperty(crypto, 'randomUUID', {
      configurable: true,
      writable: true,
      value: () => {
        const bytes = crypto.getRandomValues(new Uint8Array(16))
        bytes[6] = (bytes[6] & 0x0f) | 0x40
        bytes[8] = (bytes[8] & 0x3f) | 0x80
        const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
        return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
      },
    })
  }
}

installPolyfills()
