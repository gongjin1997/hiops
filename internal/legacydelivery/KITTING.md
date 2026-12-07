# 工程制品解析与搬运

原 Foundation 制品接口使用登记的分类、路径规则、源仓库和目标仓库。原 Model 使用工程当前环境的 SFS 或制品源桶。Go 读取选中的 classic 或 HEAM 清单，将版本和制品目录写到原接口使用的 PostgreSQL 台账。

- `structure` 支持 inline JSON 和已登记对象存储的清单。规则变量来自版本、工程、制品和已知架构，展开为对象路径或镜像目标。
- `items-process` 使用原 `projectCode` 和 `projectId`，校验记录所属分类，将 ZIP 展开到源仓库并写入源状态。
- `autoMove`、Model 的 `push` 和 `retry` 走现有制品队列。租约回执反映实际存储写入。重试保留已完成制品。
- `service/push` 根据版本选择原清单，读取服务参数文件，并在事务内创建工程、保存进度和参数、登记制品与搬运任务。
- `uploadImage` 使用现有制品记录中的归档与目标，支持单镜像 Docker TAR、OCI 镜像布局 TAR、压缩 TAR 或封装在 ZIP 内的 TAR。先核对归档架构与根文件系统摘要，再上传到已登记的 OCI Registry 命名空间，最后核对仓库返回的清单摘要。

## 镜像恢复与仓库回执

上传作业在领取时重新读取所属版本、源路径、目标命名空间和登记的基础镜像。支持 Linux amd64 和 arm64。OCI 多架构索引按已登记的系统和架构选取唯一清单，保留清单原字节、注解和配置摘要。遇到缺层时，Go 按目标配置的顺序查找同版本的基础镜像。OCI 还要求编码后的层摘要、大小和媒体类型全部吻合。已有内容损坏、匹配不到基础层或格式无法识别，都会保留失败回执。 [OCI 镜像目录](https://github.com/opencontainers/image-spec/blob/v1.1.1/image-layout.md) · [配置与文件系统层](https://github.com/opencontainers/image-spec/blob/v1.1.1/config.md) · [OCI 清单](https://github.com/opencontainers/image-spec/blob/v1.1.1/manifest.md)

队列从受限暂存目录上传各层和清单，经仓库返回的清单摘要确认后写入完成状态。已验证同版本完整基础包与缺层 Docker/OCI 归档组合，以及单独的 classic 精简附件和 HEAM 分区目录发现。仍缺可离线比对的现场专属恢复格式样件；此类条目保留在待验收表内。

## 连接与认证

在系统管理的「环境设置 → 镜像仓库」填写仓库和命名空间。服务按当前环境读取配置，在领取并核对目标后解密凭据。镜像从 SFS 或源桶直接上传到 Registry；混合制品中需要写入目标对象桶的条目单独检查。

尚未在页面登记时，安装环境从 `LIVEOPS_KITTING_MODEL_REGISTRY` 和 `LIVEOPS_KITTING_MODEL_NAMESPACE` 读取交付工程的默认仓库和命名空间。制品分类也可登记目标地址。安装环境的 `LIVEOPS_KITTING_REGISTRIES` 是按仓库主机名和可选端口索引的 JSON 对象。每个主机可配置以下一种登录方式。

| 登录方式 | 对象字段 |
|---|---|
| 静态访问令牌 | `token` |
| 仓库账号 | `username`、`password` |
| SWR 访问密钥 | `regionalProject`、`accessKey`、`secretKey` |

`regionalProject` 取仓库所在区域的云项目名称。SWR 签名由 Go 在发送时生成。支持 Registry 的 Bearer 质询、同仓库读写权限和已过期令牌刷新。独立认证站点需在对应仓库条目中登记完整的 HTTPS `tokenRealm`。其他环境独立读取各自制品分类，安装环境的登录配置仅用于安装环境。 [SWR 登录说明](https://support.huaweicloud.com/intl/en-us/usermanual-swr/swr_01_1000.html) · [Registry 令牌认证协议](https://distribution.github.io/distribution/spec/auth/token/)

## 验收

使用 PostgreSQL 16、临时文件库、签名对象存储合同服务和独立 Registry 2.8.3，回读实际写入的原始清单与各层的 SHA-256。TLS 认证夹具验证 SWR 签名、不同范围的令牌和上传中途过期后的完整重传。现场 SWR 租户鉴权、专属精简格式和客户网络连通性仍待实测。

## 原控制器受理与搬运终态

| 入口 | 原方法职责 |
|---|---|
| Foundation `autoMove` | `AutoMoveProjectPackageService.business` 建立已登记分类的上下文，提交源检查及搬运。普通包、跨仓库对象、全量镜像和 revert 镜像由后续 worker 处理。 |
| Foundation `uploadImage` | `PushProjectImageService.business` 验证版本上下文和选中的镜像，提交解包推送或恢复 worker。 |
| Model `manage/push` | `ProjectItemsAutoMover.move` 按工程读取已登记条目，先标记等待，再按普通文件、ZIP、HEAM 镜像和经典恢复调度。 |
| Model `manage/retry` | `ProjectItemsAutoMover.retry` 选失败条目并重新提交。原 Java 分批大小为 10。Go 在 PostgreSQL 按条目领取和并发运行。 |
| Model `manage/service/push` | `ProductPushAPIServiceImpl.productPush` 建工程、解析齐套路径、建进度、导入参数并发起异步推送。接收成功表示业务已受理。 |

普通制品和 ZIP 条目按字节数与 SHA-256 复核目标。已存在相同文件可直接确认。明确推送和搬运可替换已存在的不同内容。Model 的 SFS `copyFile/copyDirectory` 使用 `REPLACE_EXISTING`。Go 从同目录暂存文件原子替换，发布前重新读取同一目标版本。Native 在同一 PostgreSQL 事务按现有 SHA-256 锁定和替换。OBS 使用实际 GET 的 ETag 验证已存在版本。原版 OBS 若明确不支持写入条件，须再次核对目标后才走原普通 PUT。OBS 断线后以实际目标字节和预期 SHA-256 核对结果。普通文件校验上限为 512 MiB。

ZIP 先完整解压校验本次所有计划内文件的大小及 CRC。HEAM 的业务镜像在本版本已排入的基础镜像上传作业结束后才能领取。镜像层写入后若应答丢失，通过 Registry 的摘要和长度复核，manifest 按期望摘要复核。此前已确认的同内容可直接完成。明确推送可重新受理已完成条目，正在等待和领取的同一条目只保留一个任务。Model 重试按原接口只选择失败条目。登记的 `NZ` ZIP 规则保留压缩包，`UZ` 展开后逐个写入。无分类兼容归档保留原 Go 自动解包行为。

同登记 OBS 的 Foundation `autoMove` 使用 `CopyObject` 搬运普通对象、已预处理 ZIP 目录和普通 classic 镜像中间归档。目录按分页标记完整枚举、跳过目录标记并持久化清单。完整空清单或仅有目录标记时无需发 PUT，重启后仍按已保存的空清单完成。分页缺少续页标记、列表拒绝或响应不完整时保留失败回执。普通对象和镜像中间归档分别使用 `iscurrpackexist` 和 `ismidpackexist`。隔离回放验证源 ETag、目标版本、签名、HTTP 200 内嵌错误及丢回执后的目标字节复核。现场 OBS/SWR 和专属格式仍待核对。原控制器和 AWS SDK 证据归档于 `liveops-reconstruction/reports/foundation-same-obs/`。

现有 classic build、rootfs、HEAM 解析以原类和本地回放夹具为证。站点专有恢复格式及 SWR 实际租户、网络和外部权限仍须现场确认。

### 已独立验收的接口范围

- `Foundation uploadImage` 受理已登记版本及选中条目。真实 Registry 验证全量 ZIP/TAR、OCI、精确摘要、重发和断线复核。下游专属镜像恢复格式和站点 SWR 鉴权另在镜像执行阶段核对。
- `Model manage/push` 推送已登记路径，HTTP 回包与 PostgreSQL 作业状态分开核验。普通与 ZIP 任务通过签名 OBS、真实 SFS 及 PostgreSQL 内置对象库核验。已发布同名文件按原推送语义更新。
- `Model manage/retry` 按原 `getFailPackItems` 仅重派失败状态。已确认条目保留原写入次数。拒绝过期的存储版本后，用户再次请求重试可用新观察到的目标继续发布。
- `Foundation autoMove` 的普通包与 ZIP 已回放。完整 classic 镜像从分类登记的源 OBS `origpath` 搬运到登记的目标 OBS `mediumpath`。镜像仓库发布和 OBS 写回采用独立任务，分别更新 `iscurrpackexist` 和 `ismidpackexist`。回放覆盖两个独立对象端、本地 Registry、断线后由新进程读回、目标并发变更及显式重试。现场 OBS/SWR 与精简恢复仍逐项核对。
- `Model manage/service/push` 的工程、进度、参数和普通包入队回放已过。专属源路径发现与站点恢复输入仍记部分。

SFS 和不提供远端条件写入的旧 OBS 在发布前后读取目标。在本 Go 进程内同目标顺序发布。其他进程直接修改这些目标时，SFS 检查与替换以及旧 OBS 检查与写入之间仍有窗口，任务以最终实际字节复核状态。

经典镜像中间搬运在首次 PUT 前持久化源字节数及 SHA-256、此前目标版本和源/目标配置绑定。应答丢失且目标暂不可读时维持搬运中。租约恢复后先核对实际目标，相同字节可直接结束。已确认旧目标仍在时，只有同一源快照才可续写。源或目标版本变化时，用户可重新发起搬运以确认新的边界。原允许不同内容同名覆盖。本地回放使用远端 ETag，普通 PUT 继续沿用现有兼容分支。

HTTP 受理、队列重派和实际作业终态分别记录。原 `ProjectItemsAutoMover.exeMovingTask` 和 `PushProjectImageService.business` 会按制品类型提交恢复任务，业务进度表继续跟踪这些分支的真实产物与现场回执。
