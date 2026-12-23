// Package b2delivery builds the package JSON and folder name for delivering
// packaged HLS to the platform's Backblaze B2 bucket (bcc-media-platform
// docs/b2-delivery.md). The platform reads <folder>/package.json from B2 when it
// gets an asset.b2.delivered event, checks every file it names, and creates or
// updates the asset.
package b2delivery

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/bcc-code/bcc-media-flows/languages"
)

const (
	// EventType is the CloudEvent type the platform's jobs service imports B2 packages on.
	EventType = "asset.b2.delivered"

	// FileName is the package JSON's name inside the folder. It is uploaded last.
	FileName = "package.json"

	// Remote is the rclone remote and bucket packages are uploaded to. The remote
	// has to be configured on the rclone server with a B2 key that can write.
	Remote = "b2vod:bccm-vod-storage"

	// MasterPath is where PackageHLS writes the HLS master, relative to the folder.
	MasterPath = "cmaf/index.m3u8"

	StreamTypeCMAF = "hls_cmaf"
)

var ErrInvalidPackage = errors.New("invalid B2 package")

// Package is the package JSON (docs/b2-delivery.md §2). Paths are relative to
// the folder that holds it.
type Package struct {
	ID               string            `json:"id,omitempty"`
	Title            string            `json:"title"`
	Duration         string            `json:"duration"`
	Source           string            `json:"source,omitempty"`
	PrimaryMediaType string            `json:"primary_media_type,omitempty"`
	ChaptersFile     string            `json:"chapters_file,omitempty"`
	Streams          []Stream          `json:"streams"`
	Files            []File            `json:"files,omitempty"`
	Subtitles        map[string]string `json:"subtitles,omitempty"`
}

type Stream struct {
	Path              string   `json:"path"`
	Type              string   `json:"type"`
	Configuration     string   `json:"configuration,omitempty"`
	AudioLanguages    []string `json:"audiolanguages"`
	SubtitleLanguages []string `json:"subtitlelanguages"`
}

type File struct {
	Path             string `json:"path"`
	Mime             string `json:"mime"`
	AudioLanguage    string `json:"audiolanguage"`
	SubtitleLanguage string `json:"subtitlelanguage"`
	Resolution       string `json:"resolution"`
}

// keyRegex is the platform's limit for stream keys, folder included: the
// stream-proxy passes them to the CDN unescaped.
var keyRegex = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

var unsafeTitleChars = regexp.MustCompile(`[^0-9A-Z_.]+`)

// FolderName is the package's folder, which becomes the asset's
// main_storage_path: the title in upper case limited to [0-9A-Z_.], then "-"
// and id (a UUID). A folder is one asset, so id must be new for each asset.
func FolderName(title, id string) string {
	t := unsafeTitleChars.ReplaceAllString(strings.ToUpper(title), "_")
	t = strings.TrimLeft(strings.Trim(t, "_"), ".")
	if len(t) > 80 {
		t = strings.TrimRight(t[:80], "_")
	}
	if t == "" {
		t = "ASSET"
	}
	return t + "-" + id
}

// CheckFolder reports whether folder can hold a package: only A-Z a-z 0-9 . _ / -,
// a clean relative path with no ".." segment.
func CheckFolder(folder string) error {
	if folder == "" || !keyRegex.MatchString(folder) {
		return fmt.Errorf("%w: folder %q: only A-Z a-z 0-9 . _ / - are allowed", ErrInvalidPackage, folder)
	}
	if path.Clean(folder) != folder || strings.HasPrefix(folder, "/") {
		return fmt.Errorf("%w: folder %q is not a clean relative path", ErrInvalidPackage, folder)
	}
	if slices.Contains(strings.Split(folder, "/"), "..") {
		return fmt.Errorf("%w: folder %q has a .. segment", ErrInvalidPackage, folder)
	}
	return nil
}

// PlatformLanguage turns a flows language code ("nor", or already "no") into the
// platform's two-letter code.
func PlatformLanguage(code string) (string, error) {
	switch code {
	case "nob", "no-x-tolk":
		// Flows calls translated Norwegian no-x-tolk; the platform stores it as nb.
		return "nb", nil
	case "und":
		// The AI subtitles have no language of their own.
		return "", fmt.Errorf("%w: %q is not a language", ErrInvalidPackage, code)
	}
	if l, ok := languages.LanguagesByISO[code]; ok {
		if l.ISO6392TwoLetter == "" {
			// yue, kha: the platform uses the three-letter code too.
			return l.ISO6391, nil
		}
		return l.ISO6392TwoLetter, nil
	}
	if l, ok := languages.LanguagesByISOTwoLetter[code]; ok && l.ISO6392TwoLetter != "" {
		return l.ISO6392TwoLetter, nil
	}
	return "", fmt.Errorf("%w: no platform code for language %q", ErrInvalidPackage, code)
}

// Validate checks what the platform checks before it looks at B2, so a bad
// package fails before the upload and not after.
//
// The subtitle keys are sorted before use, so the result is deterministic.
//
//workflowcheck:ignore
func (p *Package) Validate() error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}
	if strings.TrimSpace(p.Title) == "" {
		add("title is empty")
	}
	if p.Duration == "" || p.Duration == "00:00:00:00" {
		add("duration must be > 0")
	}
	if len(p.Streams) == 0 {
		add("no streams")
	}
	rel := func(field, v string) {
		if v == "" || !keyRegex.MatchString(v) || strings.HasPrefix(v, "/") || path.Clean(v) != v || v == ".." || strings.HasPrefix(v, "../") {
			add("%s: invalid path %q", field, v)
		}
	}
	for i, s := range p.Streams {
		rel(fmt.Sprintf("streams[%d].path", i), s.Path)
		if path.Base(s.Path) != "index.m3u8" {
			add("streams[%d].path: master must be index.m3u8", i)
		}
	}
	for i, f := range p.Files {
		rel(fmt.Sprintf("files[%d].path", i), f.Path)
		if f.Mime == "" {
			add("files[%d].mime is empty", i)
		}
	}
	// Sorted, because workflows call this and the error text has to replay the same.
	for _, lang := range slices.Sorted(maps.Keys(p.Subtitles)) {
		rel("subtitles."+lang, p.Subtitles[lang])
	}
	if p.ChaptersFile != "" {
		rel("chapters_file", p.ChaptersFile)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidPackage, errors.Join(errs...))
	}
	return nil
}

// Delivered is the asset.b2.delivered event's data.
type Delivered struct {
	// JSONMetaPath is the package JSON's key in the bucket, without the bucket
	// name or a leading slash.
	JSONMetaPath string `json:"jsonMetaPath"`
}
