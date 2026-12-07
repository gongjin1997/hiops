# 原版交付页面的准备操作

交付创建与详情的准备步骤先用 `POST /deploy/project/progress/preparation` 写第 `9` 阶段的 `templateList`，再调用 `POST /deploy/project/service/init`。之后 `GET /deploy/project/service/log` 返回可展示的任务、启动和拨测配置及历史。前端原请求统一使用 `/liveops/model/api` 前缀。

| 原页面入口 | 方法与相对路径 | 已接入业务 |
|---|---|---|
| 系统配置中的数据字典 | `GET/POST/PUT/DELETE /deploy/config` | 分页、父节点、精确和正则查询。关键字查重，更新保留空扩展字段，递归删除子树 |
| 字典工作簿 | `GET /deploy/config/export/all`，`POST /deploy/config/import/file`、`/import/obs` | 读写 `dataDictionary.xlsx`，按工作簿 ID 合并，保留未列出的记录。拒绝形成父子循环 |
| 服务当前值与参数历史 | `GET /deploy/parameter/version`、`/service/last`、`/viewversion` | 按类型、作用域、键和版本分页。历史按业务键读取，当前值置于首位 |
| 服务参数编辑与准备阶段保存 | `POST /deploy/parameter/version/create/project/service`、`/save/project/service`、`/save/project/global`，`PUT /deploy/parameter/version/update/project/service`，`DELETE /deploy/parameter/version/delete/project/service` | 服务当前值按映射和键保存，全局按应用和键保存。批量更新仅写变化项。删除当前值保留已快照版本 |
| 服务参数工作簿 | `GET /deploy/parameter/version/service/last/excel`，`POST /deploy/parameter/version/service/last/excel/import/file`、`/obs` | 导出 `serviceParameter.xlsx`，导入统计有效项和变动项。映射和键忽略大小写取首项 |
| 工程准备、执行详情与本地控制 | `POST /deploy/project/service/init`、`/cancel`、`/suspend`，`GET /deploy/project/service/log` | 通过服务目录匹配模板，生成或更新当前任务，保留既有执行 ID、状态和历史。暂停置本地等待项为挂起，取消按阶段写结果 |

初始化根据字典的 `test.script.version.prefix` 筛出只用于拨测的应用模型。拨测模型补入服务目录配置，普通模型生成执行行。输入先取规格参数，再按映射和键忽略大小写填入当前服务参数。配置未明示的启动与拨测时间沿用发布默认值，显式零保留。工程按 `serviceId` 合并服务行，历史按执行 ID 关联，响应保留 `serviceHostoryList` 拼写。查询用 `projectId` 限定指定执行 ID 的范围。

模板校验、工程初始化和脚本拨测共用当前环境应用内的规格及服务参数选择。规格先占位，服务补充。旧表按整个 `mapping_name` 的根语言小写值去重，再按映射名忽略大小写筛选，因此不同的映射名和键名含下划线时也可能相撞。返回保留先选中参数的拼写。全局参数按原键独立读取。批量导入的历史希腊字母在词尾 σ 归一化上仍有 JDK 8 与 Go Unicode 库的已知差异；常规表单的映射与键名不含这类字符。

异步校验受理时一次选择整批模板的映射输入。应用部署校验在执行时合并该环境应用的当前值，IaC 在读到模板详情后再查全局值。队列格式、租约恢复及验收入口见[工程模板校验](../../docs/原异步执行与回放.md#工程模板校验的取值时点)。

Go 在一笔事务写服务行、检查配置、开始时间、调度标记和当前参数快照。参数快照只读取本地镜像。工程删除和初始化共用项目锁，删除同时清理工程快照、日志、历史与调度记录。旧制品异步写快照，并在工程删除后可能保留参数版本。差分测试分别验收这两处兼容调整。

目前日志读回使用已持久化数据。外部 IaC 即时状态、部署发起和拨测调度仍需实际适配器。字典与参数保留导入的加密文本，涉及新增保护值的写入要求另行接入兼容密钥服务。项目规格表用于初始化读取，规格维护入口和既有数据导入工具本轮未变更。

回放依据为发布制品的控制器、服务和 SQL 映射。测试用分开的 openGauss B 与 PostgreSQL 16，并用回环替身提供外部依赖。双端覆盖 57 项 HTTP 场景，涉及文件与对象存储导入、旧行保留、边界值、参数快照和错误。Go 另测目录错误的事务回滚，以及初始化与删除竞争后的关联完整性。

### 服务参数键的导入和比较

工作簿上传、历史工作簿和历史 JSON 导入共用按文件去重的逻辑。它按输入顺序拼接完整的 `mapping + "_" + name`，以原发布使用的根语言小写规则比较，保留首条。比如 `a_b/c` 与 `a/b_c` 只留首条；同一映射中的 `İ` 和 `i` 可以分别保留。规格与服务参数竞争同一键时使用相同的组合规则。按模板映射筛选属于另一种比较，Go 按原 UTF-16 大小写比较语义处理。原始拼写用于数据保存、精确查找、展示和重复导入。

工作簿按原读取器去掉字段两端不高于 U+0020 的字符，保留不换行空格及表意空格。工作表内联字符串中的转义字面拼写与共享字符串表中的解码值按各自形式读取。历史 JSON 保留字段原拼写，名称按原规则判空后可取 `key`。

Go 运行时使用随程序编译的字符表。直接从原文件重复导入可以补上旧版误丢的行；重复导入保留已有行的标识和值相同的版本。旧批次多保存的行可能已被引用或编辑，需用该批原文件和业务记录核对，数据库不会自行删除。
