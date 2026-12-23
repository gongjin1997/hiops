import { z } from 'zod'

// 页面不许用 eval（见 internal/web/site.go 的 policy）。zod 建对象校验时会先试一下能不能用，
// 所以要赶在所有校验规则之前关掉：main.tsx 第一个引入这个文件
z.config({ jitless: true })
