import type { Hue } from '@/lib/kind'

/** 分类色的两种用法：浅底配同色文字（标签、图标方块、头像），和只有文字色（跟在名称前的图标） */
export const hueSoft: Record<Hue, string> = {
  blue: 'bg-hue-blue-soft text-hue-blue',
  ochre: 'bg-hue-ochre-soft text-hue-ochre',
  plum: 'bg-hue-plum-soft text-hue-plum',
  teal: 'bg-hue-teal-soft text-hue-teal',
  violet: 'bg-hue-violet-soft text-hue-violet',
  olive: 'bg-hue-olive-soft text-hue-olive',
  slate: 'bg-hue-slate-soft text-hue-slate',
  moss: 'bg-hue-moss-soft text-hue-moss',
}
export const hueText: Record<Hue, string> = {
  blue: 'text-hue-blue',
  ochre: 'text-hue-ochre',
  plum: 'text-hue-plum',
  teal: 'text-hue-teal',
  violet: 'text-hue-violet',
  olive: 'text-hue-olive',
  slate: 'text-hue-slate',
  moss: 'text-hue-moss',
}
