package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const (
	CollectionScopeHeader  = "X-HiOPS-Collection-Scope"
	CollectionScopeVersion = "directory-tail-v1"
	CollectionSourceHeader = "X-HiOPS-Collection-Source-Size"
	ScopedCollectionKind   = "collectFileRange"
)

// Root is filled only in an authenticated handoff. It is never taken from
// an operator's request or stored in a public execution definition.
type CollectionOptions struct {
	DirectoryID string `json:"directoryId,omitempty"`
	Revision    int64  `json:"directoryRevision,omitempty"`
	Root        string `json:"root,omitempty"`
	TailBytes   int64  `json:"tailBytes,omitempty"`
}

type CollectionRange struct {
	Mode       string `json:"mode"`
	SourceSize int64  `json:"sourceSize"`
	Offset     int64  `json:"offset"`
	Length     int64  `json:"length"`
	TailBytes  int64  `json:"tailBytes,omitempty"`
}

func CollectionWindow(source, tail int64) (CollectionRange, bool) {
	if source < 1 || tail < 0 || tail > CollectionStreamMaxBytes {
		return CollectionRange{}, false
	}
	out := CollectionRange{Mode: "full", SourceSize: source, Length: source, TailBytes: tail}
	if tail != 0 {
		out.Mode = "tail"
		out.Length = min(source, tail)
		out.Offset = source - out.Length
	}
	return out, out.Length <= CollectionStreamMaxBytes
}

// ValidCollectionDirectory accepts any canonical absolute directory, "/"
// included. Collection is not limited by location: /etc, /root and /home
// can be registered like any application or log directory.
func ValidCollectionDirectory(root string) bool {
	return root == "/" || ValidOperationPath(root) && ValidCollectionPath(CollectionRoot+root)
}

func ValidCollectionRelative(file string) bool {
	return file != "" && !strings.HasPrefix(file, "/") && ValidCollectionPath(CollectionRoot+"/"+file)
}

// wire distinguishes a resolved node claim from the opaque saved options.
func ValidCollectionSelection(file string, opt *CollectionOptions, wire bool) bool {
	if opt == nil {
		return ValidCollectionPath(file)
	}
	if opt.TailBytes < 0 || opt.TailBytes > CollectionStreamMaxBytes {
		return false
	}
	if opt.DirectoryID == "" {
		return opt.Revision == 0 && opt.Root == "" && opt.TailBytes > 0 && ValidCollectionPath(file)
	}
	if len(opt.DirectoryID) != 32 || opt.Revision < 1 || !ValidCollectionRelative(file) {
		return false
	}
	if _, err := hex.DecodeString(opt.DirectoryID); err != nil {
		return false
	}
	if wire {
		return ValidCollectionDirectory(opt.Root)
	}
	return opt.Root == ""
}

func CollectionReadBinding(target, app, env, user, path string, opt *CollectionOptions) string {
	base := CollectionBinding(target, app, env, user, path)
	if opt == nil {
		return base
	}
	raw, _ := json.Marshal([]any{CollectionScopeVersion, base, opt})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
