# 开发方工作规则

动手前先读：

1. [开发指南](docs/开发指南.md)与[重构方案](重构方案.md)：当前工程布局、代码规范、门禁验证与架构约束（原过渡分析文档《系统分析现状.md》已于 P8-04 删除，历史存档见 [be28d717](https://github.com/gongjin1997/hiops/blob/be28d717a4010a598d34a6efaa8c16ce31dea6ad/系统分析现状.md)）。
2. [开发清单.md](开发清单.md)：每个大项的完成标准和记录。
3. 设计文档：[DESIGN.md](DESIGN.md) 写现行规则，[页面设计](docs/design/页面设计.md)写每一页，[决策记录](docs/design/决策记录.md)写为什么这样定。

必须做到：

- 先找到代码再下结论。写“已实现”要写出文件和函数，写“有问题”要写出根因所在的文件和函数。找不到就写“没找到”。
- 改行为就改测试。测试要能在 CI 里跑，记录里写测试名。改了步骤类型、表结构或接口字段，先搜出用到它的测试一起改。
- 推送前在本地跑相关检查：只改文档跑 `./scripts/ci --only docs`；改了 Go 跑 `./scripts/ci --only docs,checks`，再对改动的包和对应的 `test` 目录跑 `go test`，改了接口结构还要运行 `go run ./tools/genapitypes`；改了前端先 `npm run build --prefix web`，把 `internal/web/dist` 一起提交，再跑 `./scripts/ci --only frontend`。
- Go 测试要连数据库：起一个临时的 PostgreSQL 16，设好 `HIOPS_TEST_DATABASE_URL`、`HIOPS_TEST_CATALOG_DSN`、`HIOPS_TEST_RELEASE_DSN`；有 docker 就直接跑 `./scripts/ci --only go-test`。没设时数据库测试直接跳过，`go test` 照样显示 ok，不能算通过。
- 前端源码在 `web/`（`ui/` 是重写前的旧版，只作对照，不再改）。页面只用底座 `@/kit`，不直接用 Radix 和原生控件。同一种组合出现第二次就下沉到底座；改底座时同时改 DESIGN.md 对应的小节、组件总览页和测试（DESIGN.md 10.3）。浏览器基线是 Chrome 88，`check-compat` 要通过。
- 页面按 DESIGN.md 10.2 的 7 条验收，记录里逐条写结果；布局在 1280 × 720 和 1920 × 1080 下、现代 Chromium 和 Chromium 88 里都要看过。
- 提交信息不写 `[skip ci]`。推送 main 后看 GitHub CI，红了先修，再做别的。推送分支不会自动跑 CI，要验分支就在 Actions 页面手动运行。
- 写“通过”要带提交号、命令和结果，或者 GitHub 的运行编号；Go 测试写明连没连数据库。只在 Orca 里看得到的编号可以附上，但不能单独当依据。
- 用合成数据、模拟回执或拦截器验的，写“合成验证”，状态最多到“待验证”。
- 没合入 main 的不算做完。草稿推到分支，不要留在仓库外。
- 一个提交只做一件事，提交信息写子项编号、改了什么、怎么验的。
- 记录用短句，先写结论，再写还差什么。没验就写“没验”。
- 改法和设计文档已定的规则冲突时，以设计文档为准，在记录里写明。新的通用规则先写进 DESIGN.md，再改代码。
