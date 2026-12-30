# 配置中心

`items.go`、`labels.go` 和 `batch.go` 管理环境、服务、标签范围内的配置项。`parameters.go` 按服务和键为工程提供建议，为建栈读取所选标签、服务和环境中的普通值。敏感项只返回保护标志。工程快照和部署时绑定的值各自保留。

`files.go` 保存配置文件及不可变修订，供页面、应用和发布读取。`certificates.go` 管理交付预检使用的证书登记。`unified_dictionary.go` 管理字典。基础数据由 `internal/cmdb/masterdata` 维护。密钥轮换范围在 `internal/keyring/rotate/stores.go` 登记。
