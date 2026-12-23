// Package b2delivery describes a package of HLS and download files on the platform's
// Backblaze B2 bucket (bcc-media-platform docs/b2-delivery.md).
//
// Package and Stream are asset.B2IngestJSON and asset.B2StreamMeta of a newer
// bcc-media-platform than go.mod has. Use those after the next upgrade.
package b2delivery

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/bcc-code/bcc-media-flows/languages"
	"github.com/bcc-code/bcc-media-platform/backend/asset"
)

const (
	// EventType tells the platform's jobs service to import a package.
	EventType = "asset.b2.delivered"

	// FileName is the package JSON's name inside the folder. It is uploaded last.
	FileName = "package.json"

	// Remote is the rclone remote and bucket packages are uploaded to. The remote
	// has to be configured on the rclone server with a B2 key that can write.
	Remote = "b2vod:bccm-vod-storage"
)

var ErrInvalidPackage = errors.New("invalid B2 package")

// Package is the package JSON. Paths are relative to the folder that holds it.
type Package struct {
	ID               string                 `json:"id,omitempty"`
	Title            string                 `json:"title"`
	Duration         string                 `json:"duration"`
	PrimaryMediaType string                 `json:"primary_media_type,omitempty"`
	ChaptersFile     string                 `json:"chapters_file,omitempty"`
	Streams          []Stream               `json:"streams"`
	Files            []asset.IngestFileMeta `json:"files,omitempty"`
	Subtitles        map[string]string      `json:"subtitles,omitempty"`
}

type Stream struct {
	Path              string   `json:"path"`
	Type              string   `json:"type"`
	Configuration     string   `json:"configuration,omitempty"`
	AudioLanguages    []string `json:"audiolanguages,omitempty"`
	SubtitleLanguages []string `json:"subtitlelanguages,omitempty"`
}

// FolderName is the package's folder. The platform makes one asset of each folder.
func FolderName(safeTitle, id string) string {
	return strings.ToUpper(safeTitle) + "-" + id
}

// keyRegex is what the platform accepts in a path: it reaches the CDN unescaped.
var keyRegex = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// CheckPath reports whether the platform accepts the characters in a path.
func CheckPath(path string) error {
	if !keyRegex.MatchString(path) {
		return fmt.Errorf("%w: path %q: only A-Z a-z 0-9 . _ / - are allowed", ErrInvalidPackage, path)
	}
	return nil
}

// PlatformLanguage is the platform's code for a flows language code, which can be the
// three-letter one ("nor") or already the platform's ("no").
func PlatformLanguage(code string) (string, error) {
	l, ok := languages.LanguagesByISO[code]
	if !ok {
		l, ok = languages.LanguagesByISOTwoLetter[code]
	}
	if !ok || code == "" || l.ISO6391 == "und" {
		return "", fmt.Errorf("%w: no platform code for language %q", ErrInvalidPackage, code)
	}
	if l.ISO6391 == "nob" {
		// no-x-tolk in flows. The platform would map it, but it is also the HLS language.
		return "nb", nil
	}
	return l.PlatformCode(), nil
}
