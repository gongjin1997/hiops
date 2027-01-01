package agentproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

type SoftwareManifest struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	SHA512  string `json:"sha512"`
}

var ErrSoftwareManifest = errors.New("Elasticsearch 安装清单无效")
var elasticVersion = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,4}$`)
var softwareDigest = regexp.MustCompile(`^[0-9a-f]{128}$`)

// SoftwareProbe preserves a possible Elasticsearch descriptor across upload
// requests. Each JSON whitespace run becomes a single space. All six allowed
// strings are whitespace-free, so this cannot make an invalid value valid.
type SoftwareProbe []byte

func (p *SoftwareProbe) Write(data []byte) (int, error) {
	// Even with every ASCII character written as \uXXXX, a valid descriptor
	// has at most this many significant bytes, plus one space per gap.
	const characters = len("kindversionsha512elasticsearch999.999.9999") + 128
	const significant = characters*6 + len(`{"":"","":"","":""}`)
	for i, b := range data {
		switch b {
		case ' ', '\t', '\n', '\r':
			if len(*p) > 0 && (*p)[len(*p)-1] == ' ' {
				continue
			}
			b = ' '
		}
		if len(*p) >= 2*significant+1 {
			return i, ErrSoftwareManifest
		}
		*p = append(*p, b)
	}
	return len(data), nil
}

func (p SoftwareProbe) Parse() (SoftwareManifest, error) {
	var result SoftwareManifest
	// Check each key as it is parsed so a duplicate cannot substitute a digest.
	reader := json.NewDecoder(bytes.NewReader(p))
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
