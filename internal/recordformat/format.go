// Package recordformat describes the persisted v1 wire format. Binding
// domains and scope separators are part of the stored authentication contract.
// The descriptor contains no routes, header names or executable code.
package recordformat

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

type Descriptor struct {
	Format   string `json:"format"`
	Version  int    `json:"version"`
	Envelope struct {
		Parameter string
		Registry  string
		AuditLog  string
		ModelFile string
	} `json:"envelope"`
	Receipt struct {
		Provider string
		File     string
		Push     string
		Script   string
	} `json:"receipt"`
	Reference struct {
		File           string
		Package        string
		Object         string
		Mount          string
		Storage        string
		RegistryMode   string
		ArtifactSource string
	} `json:"reference"`
	Template struct {
		Component        string
		DatabaseStep     string
		PasswordFunction string
		ArchiveRoot      string
		Middle           string
		Current          string
		Manifest         string
	} `json:"template"`
	Execution struct {
		Executor    string
		TaskID      string
		Probe       string
		ProbeConfig string
		ProbeTest   string
	} `json:"execution"`
}

//go:embed v1.json
var schema []byte

var immutable = mustLoad()

func mustLoad() Descriptor {
	spec, ok := Decode(schema)
	if !ok || !spec.Compatible() {
		panic("invalid record format")
	}
	return spec
}

// V1 returns a copy. A caller cannot change the process-wide format.
func V1() Descriptor { return immutable }

// Decode admits only a complete canonical record description. Re-encoding
// rejects duplicate, unknown and reordered properties and trailing content.
// ABI compatibility is verified independently of the JSON representation.
func Decode(data []byte) (Descriptor, bool) {
	var x Descriptor
	if json.Unmarshal(data, &x) != nil || x.Format != "hiops-records" || x.Version != 1 {
		return Descriptor{}, false
	}
	canonical, err := json.MarshalIndent(x, "", "  ")
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) || bytes.Contains(data, []byte(`: ""`)) {
		return Descriptor{}, false
	}
	if !strings.HasSuffix(x.Envelope.Parameter, ":v1:") || !strings.HasSuffix(x.Envelope.AuditLog, "\x00") || !strings.HasSuffix(x.Envelope.ModelFile, "\x00") || !strings.HasSuffix(x.Reference.File, ":") || !strings.HasSuffix(x.Reference.Package, ":") || !strings.HasSuffix(x.Reference.Object, "://") {
		return Descriptor{}, false
	}
	return x, true
}

// CutFile returns the id for a typed file reference only.
func CutFile(value string) (string, bool) {
	if rest, ok := strings.CutPrefix(value, "HiopsFile:"); ok {
		return rest, true
	}
	return strings.CutPrefix(value, immutable.Reference.File)
}

func IsFile(value string) bool {
	_, ok := CutFile(value)
	return ok
}

const ParameterPrefix = "hiops:v1:"

// The pattern is shared by filters in Go and PostgreSQL. Unknown
// versions must never become plain stack defaults or visible parameters.
var protectedPattern = "^((hiops|" + regexp.QuoteMeta(immutable.Receipt.Provider) + "):[vV][0-9]+:|[A-Za-z0-9_.-]+:[vV][0-9]+:[A-Za-z0-9+/=_-]{36,})"

var versioned = regexp.MustCompile(protectedPattern)

// ProtectedPattern returns the same anchored expression used by Protected.
func ProtectedPattern() string { return protectedPattern }

func Protected(value string) bool { return value != "" && versioned.MatchString(value) }

// CutParameter accepts exactly the current and published envelopes.
// The caller must still authenticate the ciphertext under its actual owner.
func CutParameter(value string) (string, bool) {
	if raw, ok := strings.CutPrefix(value, ParameterPrefix); ok {
		return raw, true
	}
	return strings.CutPrefix(value, immutable.Envelope.Parameter)
}

// Compatible verifies the stored-data ABI independently of the embedded
// descriptor. These vectors originate in release c3882d2234e0fa4a175d46cc8ff3dc79dc062223,
// from the published v1 parameter/credential and receipt domains, reference
// schemes, template bindings and persisted execution keys. Hash each group
// of logical fields in declaration order, including field purpose, byte length
// and the raw published bytes. Reformatting a JSON document cannot change
// these invariants. Never regenerate them from an edited descriptor.
func (x Descriptor) Compatible() bool {
	if x.Version != 1 || x.Format != "hiops-records" {
		return false
	}
	return compatibleGroup("envelope", x.Envelope, "ea2452a441e4433549a9fe73ad977f3c6079f272e1924a52d44ef48320bc4056") &&
		compatibleGroup("receipt", x.Receipt, "c78e75e288c8ae7bcfff2bd975e34e47d238ce91980acfcfd99371632e3ae849") &&
		compatibleGroup("reference", x.Reference, "33cb2c7201971e4f13a78caa40755461b32004595b5b1a62e6aaf475efb69588") &&
		compatibleGroup("template", x.Template, "2d818aa90d19a09e08c6842c9550b5e044c79739a45f3977368c02113901414d") &&
		compatibleGroup("execution", x.Execution, "f2a313a4628bac825d1e670e8406b87e642b34806fff223d88f0c1507ebe0828")
}

func compatibleGroup(scope string, group any, expected string) bool {
	fields := reflect.ValueOf(group)
	names := fields.Type()
	h := sha256.New()
	for i := 0; i < fields.NumField(); i++ {
		v := fields.Field(i).String()
		fmt.Fprintf(h, "%s/%s:%d:%s\n", scope, names.Field(i).Name, len(v), v)
	}
	return fmt.Sprintf("%x", h.Sum(nil)) == expected
}
