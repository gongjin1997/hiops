// Package hostsoftware defines the typed payload used by the release API and the Linux agent.
package hostsoftware

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

type Manifest struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	SHA512  string `json:"sha512"`
}

var ErrManifest = errors.New("Elasticsearch 安装清单无效")
var elasticVersion = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,4}$`)
var Digest = regexp.MustCompile(`^[0-9a-f]{128}$`)

const MaxArchive int64 = 1 << 30

func Parse(raw []byte) (Manifest, error) {
	var result Manifest
	if len(raw) > 4096 {
		return result, ErrManifest
	}
	// Check each key as it is parsed so a duplicate cannot substitute a digest.
	reader := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := reader.Token()
	if err != nil || token != json.Delim('{') {
		return result, ErrManifest
	}
	keys := map[string]*string{"kind": &result.Kind, "version": &result.Version, "sha512": &result.SHA512}
	for reader.More() {
		token, err := reader.Token()
		key, _ := token.(string)
		out, exists := keys[key]
		if err != nil || !exists || reader.Decode(out) != nil {
			return result, ErrManifest
		}
		delete(keys, key)
	}
	end, err := reader.Token()
	if end != json.Delim('}') || err != nil || len(keys) != 0 || reader.Decode(new(any)) != io.EOF ||
		result.Kind != "elasticsearch" || !elasticVersion.MatchString(result.Version) || !Digest.MatchString(result.SHA512) {
		return Manifest{}, ErrManifest
	}
	return result, nil
}
