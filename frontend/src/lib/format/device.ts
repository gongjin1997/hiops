const first = (ua: string, names: readonly (readonly [RegExp, string])[]) =>
  names.find(([pattern]) => pattern.test(ua))?.[1] ?? ''

// 先后有讲究：Edge 的标识里也有 Chrome，Chrome 的里也有 Safari；iPhone 写着 like Mac OS X，安卓写着 Linux
const browsers = [
  [/Edg\//, 'Edge'],
  [/Chrome\//, 'Chrome'],
  [/Firefox\//, 'Firefox'],
  [/Safari\//, 'Safari'],
  [/curl\//, 'curl'],
] as const
const systems = [
  [/iPhone|iPad/, 'iOS'],
  [/Android/, 'Android'],
  [/Windows/, 'Windows'],
  [/Mac OS X/, 'macOS'],
  [/Linux/, 'Linux'],
] as const

/** 从浏览器标识里取一个可读的设备名：浏览器 + 系统。认不出来时写原文的开头。 */
export function deviceName(ua: string): string {
  if (!ua) return ''
  return [first(ua, browsers), first(ua, systems)].filter(Boolean).join(' · ') || ua.slice(0, 40)
}
