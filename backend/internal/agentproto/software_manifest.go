package agentproto

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

type SoftwareManifest struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	SHA512  string `json:"sha512"`
}

var ErrSoftwareManifest = errors.New("Elasticsearch 安装清单无效")
var elasticVersion = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,4}$`)
var softwareDigest = regexp.MustCompile(`^[0-9a-f]{128}$`)

const MaxSoftwareManifest = 4096
const MaxSoftwareArchive int64 = 1 << 30

func ParseSoftwareManifest(raw []byte) (SoftwareManifest, error) {
	var result SoftwareManifest
	if len(raw) > MaxSoftwareManifest {
		return result, ErrSoftwareManifest
	}
	// Check each key as it is parsed so a duplicate cannot substitute a digest.
	reader := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := reader.Token()
	if err != nil || token != json.Delim('{') {
		return result, ErrSoftwareManifest
	}
	keys := map[string]*string{"kind": &result.Kind, "version": &result.Version, "sha512": &result.SHA512}
	for reader.More() {
		token, err := reader.Token()
		key, _ := token.(string)
		out, exists := keys[key]
		if err != nil || !exists || reader.Decode(out) != nil {
			return result, ErrSoftwareManifest
		}
		delete(keys, key)
	}
	end, err := reader.Token()
	if end != json.Delim('}') || err != nil || len(keys) != 0 || reader.Decode(new(any)) != io.EOF ||
		result.Kind != "elasticsearch" || !elasticVersion.MatchString(result.Version) || !softwareDigest.MatchString(result.SHA512) {
		return SoftwareManifest{}, ErrSoftwareManifest
	}
	return result, nil
}
