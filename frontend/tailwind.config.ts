import animate from 'tailwindcss-animate'
import type { Config } from 'tailwindcss'
import defaultTheme from 'tailwindcss/defaultTheme'
import plugin from 'tailwindcss/plugin'

/**
 * 设计令牌都定义在 src/styles/globals.css 的 CSS 变量里（HSL 三元组），
 * 这里只做映射。换品牌色、圆角、字体时改 globals.css 即可，不用改组件。
 * 注意：保持 Tailwind v3，v4 依赖 Chrome 111+ 的 CSS 特性。
 */
const color = (name: string) => `hsl(var(--${name}) / <alpha-value>)`

const cjk = [
  '-apple-system',
  'BlinkMacSystemFont',
  '"PingFang SC"',
  '"HarmonyOS Sans SC"',
  '"Hiragino Sans GB"',
  '"Microsoft YaHei UI"',
  '"Microsoft YaHei"',
  '"Source Han Sans SC"',
  '"Noto Sans CJK SC"',
  '"WenQuanYi Micro Hei"',
  ...defaultTheme.fontFamily.sans,
]

export default {
  darkMode: 'class',
  content: ['./index.html', './src/**/*.{ts,tsx}'],
  theme: {
    extend: {
      colors: {
        border: { DEFAULT: color('border'), strong: color('border-strong') },
        shell: {
          DEFAULT: color('shell'),
          foreground: color('shell-foreground'),
          muted: color('shell-muted'),
          accent: color('shell-accent'),
          selected: color('shell-selected'),
          border: color('shell-border'),
        },
        input: { DEFAULT: color('input'), hover: color('input-hover') },
        /** 勾选框、单选、关着的开关的边框：小图形，对卡片 3:1 */
        control: color('control'),
        /** 弹窗、抽屉后面的遮罩，浅色和深色各一套透明度 */
        overlay: 'hsl(var(--overlay))',
        ring: color('ring'),
        background: color('background'),
        foreground: color('foreground'),
        card: color('card'),
        popover: color('popover'),
        primary: {
          DEFAULT: color('primary'),
          foreground: color('primary-foreground'),
          hover: color('primary-hover'),
          active: color('primary-active'),
        },
        /** 打开的控件：勾选、单选、开关、页签下划线，墨色 */
        check: { DEFAULT: color('check'), foreground: color('check-foreground') },
        /** 中性填充三级：悬停、按下、浅底按钮 */
        fill: { DEFAULT: color('fill'), hover: color('fill-hover'), active: color('fill-active') },
        muted: { DEFAULT: color('muted'), foreground: color('muted-foreground') },
        well: color('well'),
        area: color('area'),
        'disabled-foreground': color('disabled-foreground'),
        'table-hover': color('table-hover'),
        'table-border': color('table-border'),
        selected: { DEFAULT: color('selected'), border: color('selected-border') },
        tag: color('tag'),
        destructive: {
          DEFAULT: color('destructive'),
          soft: color('destructive-soft'),
          // 实心的危险按钮：深色下是沉一些的红配浅字，不用文字那种亮粉
          strong: color('destructive-strong'),
          'strong-foreground': color('destructive-strong-foreground'),
          'strong-hover': color('destructive-strong-hover'),
          'strong-active': color('destructive-strong-active'),
        },
        /** 状态色两档：不带后缀的给文字，-dot 给圆点和色条 */
        success: {
          DEFAULT: color('success'),
          soft: color('success-soft'),
          dot: color('success-dot'),
          /** 图和进度条里正常的那部分 */
          quiet: color('success-quiet'),
        },
        warning: {
          DEFAULT: color('warning'),
          soft: color('warning-soft'),
          dot: color('warning-dot'),
        },
        info: { DEFAULT: color('info'), soft: color('info-soft'), dot: color('info-dot') },
        chart: Object.fromEntries(
          [1, 2, 3, 4, 5, 6, 7, 8, 'muted'].map((n) => [n, color(`chart-${n}`)]),
        ),
        /** 分类色：标签和对象图标用，页面不直接写，经对象种类字典（lib/kind）和 Tag 的 hue */
        hue: Object.fromEntries(
          ['blue', 'ochre', 'plum', 'teal', 'violet', 'olive', 'slate', 'moss'].map((h) => [
            h,
            { DEFAULT: color(`hue-${h}`), soft: color(`hue-${h}-soft`) },
          ]),
        ),
      },
      // 字重降一档：标题靠字号和留白，不靠粗体
      fontWeight: { medium: '490', semibold: '560' },
      borderRadius: {
        lg: 'var(--radius)',
        md: 'calc(var(--radius) - 2px)',
        sm: 'calc(var(--radius) - 4px)',
        xl: 'calc(var(--radius) + 2px)',
        '2xl': 'calc(var(--radius) + 6px)',
      },
      fontFamily: {
        /*
         * 西文和数字用 Figtree，中文用随工程打包的思源黑体（Noto Sans SC，可变字重），两者都是开源 OFL 协议。
         * 中文字体按 Unicode 区段拆成约 100 个小文件（每个几十 KB），页面只下载用到的字，离线和 Chrome 88 都能用。
         * 不再依赖各电脑的系统字体：同一个页面在 Windows、苹果、Linux 上看起来一样，粗体是真粗体不是模拟的。
         * 系统黑体留在后面兜底（字体文件还没下载完的一瞬间）。
         */
        sans: ['"Figtree Variable"', '"Noto Sans SC Variable"', ...cjk],
        /* 大号数字：和正文同一套字体（taste：衬线只在品牌本身或明确要求时用），靠字号和字重区分 */
        display: ['"Figtree Variable"', '"Noto Sans SC Variable"', ...cjk],
        mono: [
          'ui-monospace',
          'SFMono-Regular',
          'Menlo',
          'Consolas',
          '"Liberation Mono"',
          'monospace',
        ],
      },
      /*
       * 产品界面用固定字号阶梯，页面里不写零散的 px：
       *   正文和控件 11 / 12 / 13 / 14，区块标题 15，页面标题 16 / 18 / 22，
       *   数字展示 24 / 28 / 32（指标条、统计卡、价格），代码和日志 12.5（等宽字在 13 下显大）
       */
      fontSize: {
        '3xs': ['0.625rem', { lineHeight: '0.875rem' }],
        '2xs': ['0.6875rem', { lineHeight: '1rem' }],
        code: ['0.78125rem', { lineHeight: '1.25rem' }],
        '15': ['0.9375rem', { lineHeight: '1.375rem' }],
        'num-sm': ['1.5rem', { lineHeight: '2rem', letterSpacing: '-0.01em' }],
        'num-lg': ['2rem', { lineHeight: '2.5rem', letterSpacing: '-0.01em' }],
        xs: ['0.75rem', { lineHeight: '1.125rem' }],
        '13': ['0.8125rem', { lineHeight: '1.25rem' }],
        sm: ['0.875rem', { lineHeight: '1.375rem' }],
        base: ['1rem', { lineHeight: '1.5rem' }],
        lg: ['1.125rem', { lineHeight: '1.625rem' }],
        xl: ['1.375rem', { lineHeight: '1.875rem' }],
        '2xl': ['1.75rem', { lineHeight: '2.25rem' }],
      },
      spacing: {
        sidebar: 'var(--sidebar-width)',
        'sidebar-collapsed': 'var(--sidebar-collapsed)',
      },
      transitionTimingFunction: {
        DEFAULT: 'var(--ease-out)',
        out: 'var(--ease-out)',
      },
      transitionDuration: {
        DEFAULT: '160ms',
      },
      boxShadow: {
        xs: '0 1px 2px 0 rgb(60 50 40 / 0.05)',
        pop: '0 10px 30px -8px rgb(60 50 40 / 0.16), 0 2px 8px -2px rgb(60 50 40 / 0.06)',
        sheet: '0 16px 48px -12px rgb(60 50 40 / 0.22)',
      },
      keyframes: {
        'route-progress': {
          '0%': { transform: 'translateX(-100%)' },
          '100%': { transform: 'translateX(250%)' },
        },
        // 像素加载动画：格子依次出现，保持一会儿，再依次擦掉（配合 steps 按步跳）
        'pixel-type': {
          '0%': { opacity: '0' },
          '5%': { opacity: '1' },
          '60%': { opacity: '1' },
          '62%': { opacity: '0' },
          '100%': { opacity: '0' },
        },
        'pixel-blink': { '0%': { opacity: '1' }, '50%': { opacity: '0' } },
      },
      animation: {
        'route-progress': 'route-progress 1.1s cubic-bezier(0.65, 0, 0.35, 1) infinite',
        'pixel-type': 'pixel-type 2.4s steps(1, end) infinite both',
        'pixel-blink': 'pixel-blink 0.8s steps(1, end) infinite',
      },
    },
  },
  plugins: [
    animate,
    // flow：视口矮于 600 或窄于 768 时，卡片不再撑满视口，改成按内容排、整页滚动。
    // 和 src/lib/compat/useMedia.ts 的 FLOW_QUERY 是同一个条件
    plugin(({ addVariant }) => {
      addVariant('flow', ['@media (max-height: 599px)', '@media (max-width: 767px)'])
    }),
  ],
} satisfies Config
