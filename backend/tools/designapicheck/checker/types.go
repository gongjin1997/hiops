// Package checker extracts /api/v1 endpoint references from DESIGN.md and
// verifies them against the offline OpenAPI 3.1 document produced by
// app.CollectOpenAPIDocument.
package checker

// RefKind classifies each /api/v1 reference discovered in DESIGN.md.
type RefKind string

const (
	// KindEndpoint is an active concrete or parameterized /api/v1 endpoint that
	// must match an operation in the OpenAPI document.
	KindEndpoint RefKind = "endpoint"
	// KindPrefixTemplate is an active prefix placeholder ending in "…" or "..."
	// (for example, "/api/v1/environments/{env}/…") that must match at least one
	// OpenAPI route sharing the normalized prefix.
	KindPrefixTemplate RefKind = "prefix_template"
	// KindPrefixOnly is a bare "/api/v1" or "/api/v1/" protocol prefix mention.
	KindPrefixOnly RefKind = "prefix_only"
	// KindComment is a reference inside a Markdown HTML comment or code comment.
	KindComment RefKind = "comment"
	// KindHistorical is a reference inside a revoked/cancelled heading section,
	// strikethrough span, or inline clause explicitly marked as revoked/removed.
	KindHistorical RefKind = "historical"
)

// FindingKind identifies why a documented reference disagrees with OpenAPI.
type FindingKind string

const (
	FindingMissingPath   FindingKind = "missing_path"
	FindingMissingMethod FindingKind = "missing_method"
	FindingMissingPrefix FindingKind = "missing_prefix"
	FindingMissingQuery  FindingKind = "missing_query"
)

// Options controls consistency checking behavior.
type Options struct {
	// StrictQuery promotes undeclared query parameters from advisories to
	// failing findings.
	StrictQuery bool
}

// Reference records a single /api/v1 occurrence (or expanded sibling shorthand)
// extracted from a Markdown design document.
type Reference struct {
	Line           int      `json:"line"`
	Method         string   `json:"method,omitempty"`
	Raw            string   `json:"raw"`
	RawPath        string   `json:"rawPath"`
	RelativePath   string   `json:"relativePath"`
	NormalizedPath string   `json:"normalizedPath"`
	QueryParams    []string `json:"queryParams,omitempty"`
	Kind           RefKind  `json:"kind"`
	Shorthand      bool     `json:"shorthand,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	Heading        string   `json:"heading,omitempty"`
}

// UniqueEndpoint aggregates repeated active endpoint references by (Method, NormalizedPath).
type UniqueEndpoint struct {
	Method         string   `json:"method,omitempty"`
	NormalizedPath string   `json:"normalizedPath"`
	MatchedOpenAPI string   `json:"matchedOpenapiPath,omitempty"`
	OpenAPIMethods []string `json:"openapiMethods,omitempty"`
	Lines          []int    `json:"lines"`
	Count          int      `json:"count"`
	QueryParams    []string `json:"queryParams,omitempty"`
	Matched        bool     `json:"matched"`
}

// Finding describes one discrepancy between DESIGN.md and OpenAPI.
type Finding struct {
	Kind             FindingKind `json:"kind"`
	Line             int         `json:"line"`
	Method           string      `json:"method,omitempty"`
	Raw              string      `json:"raw"`
	NormalizedPath   string      `json:"normalizedPath"`
	MatchedOpenAPI   string      `json:"matchedOpenapiPath,omitempty"`
	AvailableMethods []string    `json:"availableMethods,omitempty"`
	MissingParams    []string    `json:"missingParams,omitempty"`
	Message          string      `json:"message"`
}

// Summary aggregates counts across the checked design document.
type Summary struct {
	TotalReferences int `json:"totalReferences"`
	ActiveEndpoints int `json:"activeEndpoints"`
	UniqueEndpoints int `json:"uniqueEndpoints"`
	DuplicateRefs   int `json:"duplicateReferences"`
	PrefixTemplates int `json:"prefixTemplates"`
	PrefixOnly      int `json:"prefixOnly"`
	Comments        int `json:"comments"`
	Historical      int `json:"historical"`
	MissingPaths    int `json:"missingPaths"`
	MissingMethods  int `json:"missingMethods"`
	MissingPrefixes int `json:"missingPrefixes"`
	QueryAdvisories int `json:"queryAdvisories"`
	TotalFindings   int `json:"totalFindings"`
}

// Report is the complete deterministic output of a consistency check.
type Report struct {
	DocPath         string           `json:"docPath"`
	OpenAPIPaths    int              `json:"openapiPaths"`
	OpenAPIOps      int              `json:"openapiOperations"`
	References      []Reference      `json:"references"`
	UniqueEndpoints []UniqueEndpoint `json:"uniqueEndpoints"`
	Findings        []Finding        `json:"findings"`
	QueryAdvisories []Finding        `json:"queryAdvisories,omitempty"`
	Summary         Summary          `json:"summary"`
}
