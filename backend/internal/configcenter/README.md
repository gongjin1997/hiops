# 配置中心模块

本包管理环境里的配置标签、配置项和数据字典。标签和配置项在 `labels.go`、`items.go`、`batch.go`，数据字典在 `unified_dictionary.go`。
每个环境的数据在自己的 schema 里；敏感值加密保存，密文登记在 `internal/keyring/rotate/stores.go`。
企业、区域、安全域在 `internal/cmdb/masterdata`。
