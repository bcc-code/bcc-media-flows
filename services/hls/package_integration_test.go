package hls

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var uriAttr = regexp.MustCompile(`URI="([^"]+)"`)

// playlistRefs returns every URI a playlist references.
func playlistRefs(t *testing.T, playlist string) []string {
	b, err := os.ReadFile(playlist)
	require.NoError(t, err)
	var refs []string
	for _, line := range strings.Split(string(b), "\n") {
		if m := uriAttr.FindStringSubmatch(line); m != nil {
			refs = append(refs, m[1])
		} else if line != "" && !strings.HasPrefix(line, "#") {
			refs = append(refs, line)
		}
	}
	return refs
}

// Runs the real ffmpeg and Shaka Packager. Set PACKAGER, or have packager on PATH.
func TestPackage_RealPackager(t *testing.T) {
	for _, bin := range []string{Packager(), "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not found", bin)
		}
	}

	dir := t.TempDir()
	render := func(name, size string, tracks int) string {
		out := filepath.Join(dir, name)
		args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=" + size + ":r=25:d=12"}
		for range tracks {
			args = append(args, "-f", "lavfi", "-i", "sine=d=12:r=48000")
		}
		args = append(args, "-map", "0:v")
		for i := range tracks {
			args = append(args, "-map", string(rune('1'+i))+":a")
		}
		args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
			"-g", "48", "-keyint_min", "48", "-sc_threshold", "0", "-c:a", "aac", out)
		b, err := exec.Command("ffmpeg", args...).CombinedOutput()
		require.NoError(t, err, string(b))
		return out
	}
	srt := filepath.Join(dir, "no.srt")
	require.NoError(t, os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nHei\n\n2\n00:00:07,000 --> 00:00:09,000\nHallo\n"), 0o600))

	out := filepath.Join(dir, "package")
	in := Input{
		Renditions: []Rendition{
			{File: render("720.mp4", "1280x720", 2), AudioLanguages: []string{"no", "en"}, AudioNames: []string{"Norsk", "English"}},
			{File: render("360.mp4", "640x360", 1), AudioLanguages: []string{"de"}, AudioNames: []string{"Deutsch"}},
		},
		Subtitles:     map[string]string{"no": srt},
		SubtitleNames: map[string]string{"no": "Norsk tekst"},
		OutputDir:     out,
		WorkDir:       out + "-work",
	}

	// Twice into the same folder: a retried activity starts on a used one.
	for range 2 {
		res, err := Package(context.Background(), in, []string{"no"}, nil)
		require.NoError(t, err)
		require.Equal(t, []string{"no", "en", "de"}, res.AudioLanguages)

		cmaf := filepath.Join(out, "cmaf")
		master := filepath.Join(out, res.Master)
		referenced := map[string]bool{master: true}
		playlists := playlistRefs(t, master)
		b, err := os.ReadFile(master)
		require.NoError(t, err)
		require.Contains(t, string(b), `LANGUAGE="no",NAME="Norsk tekst",DEFAULT=NO`, "subtitles are named and off by default")
		require.GreaterOrEqual(t, len(playlists), 6, "2 videos, 3 audio, 1 subtitle")
		for _, pl := range playlists {
			require.NotEqual(t, "index.m3u8", filepath.Base(pl), "the stream-proxy takes every index.m3u8 for a master")
			require.False(t, filepath.IsAbs(pl) || strings.Contains(pl, "..") || strings.Contains(pl, "://"), pl)
			pl = filepath.Join(cmaf, pl)
			referenced[pl] = true
			for _, ref := range playlistRefs(t, pl) {
				require.False(t, filepath.IsAbs(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "://"), ref)
				f := filepath.Join(filepath.Dir(pl), ref)
				require.FileExists(t, f)
				referenced[f] = true
			}
		}
		require.NoError(t, filepath.WalkDir(cmaf, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				require.True(t, referenced[p], "not referenced by any playlist: %s", p)
			}
			return err
		}))
		require.FileExists(t, filepath.Join(out, res.SubtitleFiles["no"]))
		require.NoDirExists(t, in.WorkDir)

		// The whole presentation decodes.
		b, err = exec.Command("ffmpeg", "-v", "error", "-allowed_extensions", "ALL", "-i", master, "-map", "0:v", "-map", "0:a", "-f", "null", "-").CombinedOutput()
		require.NoError(t, err, string(b))
		require.Empty(t, string(b))
	}
}
