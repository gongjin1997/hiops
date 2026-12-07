package legacyappmodel

import (
	"context"
	"strings"
)

// HistoricalDNSReader reads a single DNS record from its accepted application.
type HistoricalDNSReader struct{ *historicalRuntimeReader }

func DecodeHistoricalDNSReaders(raw string) (map[string]*HistoricalDNSReader, error) {
	const invalid = "归档 DNS 详情连接配置无效"
	configs, err := decodeHistoricalRuntimeConfigs[historicalRuntimeConnection](raw, invalid)
	if err != nil || configs == nil {
		return nil, err
	}
	readers := make(map[string]*HistoricalDNSReader, len(configs))
	for environment, config := range configs {
		reader, err := newHistoricalRuntimeReader(environment, "dns", "", config, invalid)
		if err != nil {
			return nil, err
		}
		readers[environment] = &HistoricalDNSReader{reader}
	}
	return readers, nil
}

func (p *Provider) WithHistoricalDNSReader(reader *HistoricalDNSReader) *Provider {
	if p == nil && reader == nil {
		return nil
	}
	var scoped Provider
	if p != nil {
		scoped = *p
	}
	scoped.historicalDNS = reader
	return &scoped
}

type historicalDNSResult struct {
	Status             string `json:"status"`
	ConfirmedResources int    `json:"confirmedResources"`
}

func (reader *HistoricalDNSReader) detail(ctx context.Context, id, actor string) historicalDNSResult {
	unknown := historicalDNSResult{Status: "unconfirmed"}
	config := reader.connection
	data, metadata := reader.runtimeApplication(ctx, id, actor, config.SourceApp, config.AuthorizationTenant, document{})
	switch strings.ToLower(metadata.string("status")) {
	case "success":
		count := objectField(data, "num")
		total, success, imported := iacResourceCount(count["totalNum"]), iacResourceCount(count["successNum"]), iacResourceCount(count["importNum"])
		// The original DNS create operation submits exactly one component.
		if total == 1 && (success == 1 && imported == 0 || success == 0 && imported == 1) && objectField(data, "success") != nil {
			return historicalDNSResult{Status: "success", ConfirmedResources: 1}
		}
	case "fail":
		return historicalDNSResult{Status: "fail"}
	case "failed":
		if objectField(data, "fail") != nil {
			return historicalDNSResult{Status: "fail"}
		}
	case "running", "pending":
		return historicalDNSResult{Status: "running"}
	}
	return unknown
}
