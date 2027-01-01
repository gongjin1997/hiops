package agentproto

import (
	"bufio"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LinuxRelease describes the installed system, not a compatible family.
// A missing release is different from a generic Linux installation medium.
type LinuxRelease struct {
	ID      string `json:"id" label:"发行版标识" required:"true"`
	Version string `json:"version" label:"发行版版本" required:"true"`
	Variant string `json:"variant,omitempty" label:"发行版类型"`
	Build   string `json:"build,omitempty" label:"系统构建标识"`
}

var releaseField = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func (r LinuxRelease) Valid() bool {
	return r.ID == strings.ToLower(r.ID) && releaseField.MatchString(r.ID) && releaseField.MatchString(r.Version) &&
		(r.Variant == "" || releaseField.MatchString(r.Variant)) && len(r.Build) <= 256 && utf8.ValidString(r.Build) &&
		strings.TrimSpace(r.Build) == r.Build && strings.IndexFunc(r.Build, unicode.IsControl) < 0
}

func (r LinuxRelease) String() string {
	name := r.ID + " " + r.Version
	if r.Variant != "" {
		name += " " + r.Variant
	}
	if r.Build != "" {
		name += " · " + r.Build
	}
	return name
}

// Read only known scalar keys. Never evaluate the file as shell syntax,
// combine two os-release files or substitute ID_LIKE for ID.
func LocalLinuxRelease(root fs.FS) *LinuxRelease {
	f, err := root.Open("etc/os-release")
	if err != nil {
		f, err = root.Open("usr/lib/os-release")
	}
	if err != nil {
		return nil
	}
	defer f.Close()
	var r LinuxRelease
	fields := map[string]*string{"ID": &r.ID, "VERSION_ID": &r.Version, "VARIANT_ID": &r.Variant, "BUILD_ID": &r.Build}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(lines.Text()), "=")
		dst := fields[key]
		if !ok || dst == nil {
			continue
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		*dst = value
	}
	if lines.Err() != nil {
		return nil
	}
	r.ID = strings.ToLower(r.ID)
	if r.Build == "" && (r.ID == "kylin" || r.ID == "uos" || r.ID == "centos") {
		if marker, e := root.Open("etc/" + r.ID + "-release"); e == nil {
			defer marker.Close()
			s := bufio.NewScanner(io.LimitReader(marker, 258))
			if s.Scan() {
				r.Build = strings.TrimSpace(s.Text())
			}
		}
	}
	if !r.Valid() {
		return nil
	}
	return &r
}
