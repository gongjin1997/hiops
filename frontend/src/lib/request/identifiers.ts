export const validId = (value: unknown): value is string =>
  typeof value === 'string' &&
  !!value &&
  value === value.trim() &&
  !/[\p{Cc}\p{Cs}]/u.test(value) &&
  value !== '.' &&
  value !== '..'
export const validSegment = (v: unknown): v is string => validId(v) && !/[\\/]/u.test(v)
