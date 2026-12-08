# Foundation CloudDragon 制品接入

原入口为 `POST /liveops/foundation/api/file/downLoadFileByCloudDragon`，用 `operationType` 选择 `query`、`downLoad` 或 `Lable`。原控制器的 `Lable` 分支检查制品、变更单、用户和时间范围并获取 SOA 授权。

部署时使用环境变量 `LIVEOPS_FOUNDATION_CLOUDDRAGON_` 前缀。目录查询需要 `CATALOG_URL`、`TOKEN_URL`、`ACCOUNT`、`CREDENTIAL`、`SCOPES`。授权范围数组每项含 `environment`、`appId`、`repoName`。HEDS 使用 `MODE=heds` 并配置 `ENTERPRISE`、`PROJECT`。下载还需指定 `SIGNATURE_BASE`、绝对路径 `CMS_TRUST_FILE` 和服务端 OpenSSL，可用 `OPENSSL` 指定其绝对路径。有独立 CMC 授权时使用 `SIGNATURE_TOKEN`。

文件来自当前环境已登记的仓库，原二进制下载接口的目标和操作者由服务端设置。通过实际 CMS 签名校验后，内容及目录在同一事务写入环境文件库和原 `ops_file_t`，文件信息包含长度、MD5 和 SHA-256。用原环境文件下载接口可以按返回的 `fileUrl` 读取。环境已登记 OBS 时，先按原签名协议上传同一份验签字节及文件名、来源元数据，回读核对长度和 SHA-256 后再登记环境文件与目录。显式设置 `OBS_ENABLED=false` 对应原关闭分支；设为 `true` 时缺少存储配置或回执会返回失败。

`TestFoundationCloudDragonByteReplayPostgres` 在隔离 TLS 和 PostgreSQL 上验证原查询、授权、真正的二进制和 CMS、篡改拒绝、跨环境隔离、OBS 拒绝、OBS 回读变更、环境回放字节与目录对应以及 `Lable` 分支。`TestFoundationCloudDragonHEDSContract` 验证原 HEDS 授权回执和目录检索协议，包括 HTTP 201 的 SOA 授权信封。
