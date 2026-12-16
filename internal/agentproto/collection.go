package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CollectionKind is distinct from legacy pushfile so an older agent cannot
// silently ignore the identity and pre-read checks on a scoped collection.
const (
	CollectionKind           = "collectFile"
	CollectionHeader         = "X-HiOPS-Collection"
	CollectionVersion        = "exchange-user-v1"
	CollectionUserHeader     = "X-HiOPS-Collection-User"
	CollectionRoot           = "/opt/hiops/files"
	CollectionMaxBytes       = 8 << 20 // unchanged for unnegotiated or inherited work
	CollectionStreamHeader   = "X-HiOPS-Collection-Stream"
	CollectionStreamVersion  = "frames-v1"
	CollectionStreamMaxBytes = 1 << 30
)

// ValidCollectionUser checks the account name a node program reports. Every
// account collects, root included: the node reads with its own identity.
var ValidCollectionUser = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}$`).MatchString

// ValidCollectionPath accepts one canonical file path below the exchange
// area. Hidden names and any other file name characters are allowed; only
// empty or space-padded segments and control characters are refused.
func ValidCollectionPath(file string) bool {
	const prefix = CollectionRoot + "/"
	if !strings.HasPrefix(file, prefix) || !utf8.ValidString(file) || !ValidOperationPath(file) || strings.TrimSpace(file) != file || strings.IndexFunc(file, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(file, prefix), "/") {
		if part == "" || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

// CollectionBinding compares the exact work returned by the authenticated
// claim with the server's current scope. It grants no permissions on its own.
func CollectionBinding(target, application, environment, user, path string) string {
	raw, _ := json.Marshal([]string{CollectionVersion, target, application, environment, user, path})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
