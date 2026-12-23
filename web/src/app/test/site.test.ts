import { describe, expect, it } from 'vitest'
import { describeSite } from '../shell/site'
import { msg } from '@/i18n'

const T = msg.shell.site
const sample = { name: ' Site A ', timezone: 'Asia/Tokyo', version: '1' }

describe('site in the application header', () => {
  it('distinguishes loading, absent and failed without assuming a zone', () => {
    expect(describeSite(undefined, true, false)).toMatchObject({ name: T.loading, id: '' })
    expect(describeSite(undefined, false, false)).toMatchObject({ name: T.missing, id: '' })
    expect(describeSite(undefined, false, true)).toMatchObject({ name: T.failed, id: '' })
  })
  it('keeps the last site and warns on refresh failure', () => {
    expect(describeSite(sample, false, true)).toMatchObject({
      name: 'Site A',
      zone: msg.release.schedules.zoneNames[sample.timezone],
      id: sample.timezone,
      stale: true,
    })
  })
  it('defaults only blank fields', () => {
    expect(describeSite({ ...sample, name: ' ', timezone: '' }, false, false)).toMatchObject({
      name: T.unnamed,
      id: 'Asia/Shanghai',
      defaulted: true,
    })
    expect(describeSite({ ...sample, timezone: 'Asia/Shanghai' }, false, false).defaulted).toBe(
      false,
    )
  })
  it('uses the actual IANA name when there is no translated label', () => {
    const timezone = 'Asia/Kathmandu'
    expect(describeSite({ ...sample, timezone }, false, false)).toMatchObject({
      zone: timezone,
      invalid: false,
    })
  })
  it('keeps an unrecognized identifier for diagnosis', () => {
    expect(describeSite({ ...sample, timezone: 'Missing/Zone' }, false, false)).toMatchObject({
      zone: T.invalid,
      invalid: true,
      id: 'Missing/Zone',
    })
  })
})
