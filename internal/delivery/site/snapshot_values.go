package site

import (
	"context"
	"database/sql"
	"encoding/base64"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
)

// FrozenParameters separates the site's shared input from the effective
// values actually used by a particular set of versions. Plain is sealed
// before persistence. Only Entries belongs in reports.
type FrozenParameters struct {
	Plain        map[string]string `json:"-"`
	Entries      []ParamSnapshotEntry
	SourceDigest string
	Digest       string
}

// Preserve the existing sealed string map. A multi-version plan only
// needs a version prefix for defaults, never a copy of every saved value.
// Encode arbitrary legacy IDs so separators cannot create key aliases.
func versionPrefix(id string) string {
	if id == "" {
		return ""
	}
	return "version|" + base64.RawURLEncoding.EncodeToString([]byte(id)) + "|"
}

func (p ParamSnapshotEntry) SnapshotKey() string {
	return versionPrefix(p.VersionID) + paramLookupKey(p.Scope, p.ServiceName, p.Key)
}

// ParamsForService selects the exact frozen version. Old snapshots contain
// only unprefixed keys. Within a scope the frozen default replaces a blank
// site value, then the entire service scope overrides the environment.
func ParamsForService(plain map[string]string, versionID, service string) map[string]string {
	out := make(map[string]string)
	versionKey := versionPrefix(versionID)
	apply := func(prefix string) {
		for key, value := range plain {
			if name, ok := strings.CutPrefix(key, prefix); ok {
				out[name] = value
			}
		}
	}
	scope := func(prefix string) {
		apply(prefix)
		if versionKey != "" {
			apply(versionKey + prefix)
		}
	}
	scope("environment||")
	if name := strings.TrimSpace(service); name != "" {
		scope("service|" + name + "|")
	}
	return out
}

// FreezeParametersTx is only used when a new snapshot is explicitly
// requested. Never consult current defaults when opening a previous run.
func (s *Service) FreezeParametersTx(ctx context.Context, tx *sql.Tx, envID, product string, ids, labels []string) (FrozenParameters, error) {
	plain, entries, source, err := s.LoadParamSnapshotDataTx(ctx, tx, envID, product)
	if err != nil {
		return FrozenParameters{}, err
	}
	defs, err := snapshotDefinitionsTx(ctx, tx, envID, product, ids, labels, true)
	if err != nil {
		return FrozenParameters{}, err
	}
	if len(ids) == 1 && len(labels) == 0 {
		// Keep the original format for the common single-version case.
		plain, entries = ResolveParamSnapshot(plain, entries, defs[ids[0]])
	} else {
		entries = freezeVersionDefaults(plain, entries, defs)
	}
	return FrozenParameters{Plain: plain, Entries: entries, SourceDigest: source, Digest: computeParamDigest(plain)}, nil
}

func freezeVersionDefaults(plain map[string]string, entries []ParamSnapshotEntry, defs map[string][]version.ParamDefinition) []ParamSnapshotEntry {
	ids := make([]string, 0, len(defs))
	for id := range defs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		prefix := versionPrefix(id)
		for _, d := range defs[id] {
			key := paramLookupKey(d.Scope, d.Service, d.Key)
			value, used := parameterValue(plain[key], d)
			if !used {
				continue
			}
			plain[prefix+key] = value
			entries = append(entries, ParamSnapshotEntry{
				VersionID: id, Scope: d.Scope, ServiceName: d.Service, Key: d.Key, Value: value,
			})
		}
	}
	maskSnapshotEntries(entries, defs)
	return entries
}
