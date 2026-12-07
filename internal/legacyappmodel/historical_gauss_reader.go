package legacyappmodel

import (
	"context"
	"errors"
	"strings"
)

type historicalGaussConnection struct {
	historicalRuntimeConnection
	ProviderApp string `json:"providerApp"`
}

// HistoricalGaussReader queries an already accepted application through the
// registered Runtime checkDeploy operation.
type HistoricalGaussReader struct {
	runtime     *historicalRuntimeReader
	providerApp string
}

func DecodeHistoricalGaussReaders(raw string) (map[string]*HistoricalGaussReader, error) {
	const invalid = "归档 Gauss 详情连接配置无效"
	configs, err := decodeHistoricalRuntimeConfigs[historicalGaussConnection](raw, invalid)
	if err != nil || configs == nil {
		return nil, err
	}
	out := make(map[string]*HistoricalGaussReader, len(configs))
	for env, config := range configs {
		if !validHistoricalEC2ID(config.ProviderApp) {
			return nil, errors.New(invalid)
		}
		reader, err := newHistoricalRuntimeReader(env, "gauss", config.ProviderApp, config.historicalRuntimeConnection, invalid)
		if err != nil {
			return nil, err
		}
		out[env] = &HistoricalGaussReader{runtime: reader, providerApp: config.ProviderApp}
	}
	return out, nil
}

func (p *Provider) WithHistoricalGaussReader(reader *HistoricalGaussReader) *Provider {
	if p == nil && reader == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.historicalGauss = reader
	return &scoped
}

func (reader *HistoricalGaussReader) detail(ctx context.Context, id, actor, name string) string {
	// The released Gauss step used commonConfig.appid for both Runtime
	// headers and IAM project. A task's own app is in the application name.
	data, metadata := reader.runtime.runtimeApplication(ctx, id, actor, reader.providerApp, reader.providerApp, nil)
	if metadata == nil || metadata.string("name") != name {
		return "unconfirmed"
	}
	for _, row := range []document{data, metadata} {
		for key, value := range row {
			if strings.EqualFold(key, "name") && value != name {
				return "unconfirmed"
			}
		}
	}
	switch metadata.string("status") {
	case "SUCCESS":
		if iacReplyEmptyError(data["fail"]) {
			return "success"
		}
	case "FAILED":
		if objectField(data, "fail") != nil {
			return "fail"
		}
	case "RUNNING", "PENDING", "running", "pending":
		return "running"
	}
	return "unconfirmed"
}
