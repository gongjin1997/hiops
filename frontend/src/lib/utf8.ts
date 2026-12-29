const encoder = new TextEncoder()

export const utf8Bytes = (value: string) => encoder.encode(value).length
