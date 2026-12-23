import { expect, it } from 'vitest'
import { parseAddresses, serverAddresses } from '../addresses'

it('机器地址：一行一个、一段、带端口，重复的只算一次', () => {
  expect(parseAddresses('10.0.0.11-13\n10.0.0.12\n node-a:2222，10.0.1.1-2:2200')).toEqual([
    '10.0.0.11',
    '10.0.0.12',
    '10.0.0.13',
    'node-a:2222',
    '10.0.1.1:2200',
    '10.0.1.2:2200',
  ])
  expect(parseAddresses('10.0.0.9-1 10.0.0.1-300')).toEqual(['10.0.0.9-1', '10.0.0.1-300']) // 写错的原样留着，由平台报错
  expect(parseAddresses('  ')).toEqual([])
})

it('平台地址：用本机地址打开时，先给机器连得上的', () => {
  expect(
    serverAddresses('http://10.0.0.1:8080', ['http://10.0.0.1:8080', 'http://172.17.0.1:8080']),
  ).toEqual(['http://10.0.0.1:8080', 'http://172.17.0.1:8080'])
  expect(serverAddresses('http://127.0.0.1:8080', ['http://10.0.0.1:8080'])).toEqual([
    'http://10.0.0.1:8080',
    'http://127.0.0.1:8080',
  ])
  expect(serverAddresses('http://localhost:8080', [])).toEqual(['http://localhost:8080'])
})
