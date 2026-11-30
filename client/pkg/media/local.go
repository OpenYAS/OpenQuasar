package media

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	localURLScheme          = "local://"
	maxLocalMediaFiles      = 500
	maxLocalPlaylistBytes   = 512 * 1024
	maxLocalPlaylistEntries = 100
)

var (
	errLocalRootDisabled = errors.New("локальная медиатека отключена: local_media_root не задан")
	errUnsafeLocalPath   = errors.New("небезопасный путь локального медиафайла")
	errUnsupportedExt    = errors.New("неподдерживаемый формат локального файла (поддерживаются .wav, .mp3, .pcm)")
)

type LocalMediaEntry struct {
	RelPath   string `json:"rel_path"`
	Name      string `json:"name"`
	Ext       string `json:"ext"`
	SizeBytes int64  `json:"size_bytes"`
}

func canonicalRoot(rootDir string) (string, error) {
	trimmed := strings.TrimSpace(rootDir)
	if trimmed == "" {
		return "", errLocalRootDisabled
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", fmt.Errorf("%w: %v", errUnsafeLocalPath, err)
	}
	realRoot, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(realRoot)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: root is not a directory", errUnsafeLocalPath)
	}
	return realRoot, nil
}

func resolveSafePathWithExts(rootDir, rawPath string, allowedExts ...string) (relSlash, realTarget string, err error) {
	if strings.ContainsRune(rawPath, 0) {
		return "", "", errUnsafeLocalPath
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(rawPath, localURLScheme))
	if trimmed == "" || strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return "", "", errUnsafeLocalPath
	}
	realRoot, err := canonicalRoot(rootDir)
	if err != nil {
		return "", "", err
	}

	native := filepath.FromSlash(trimmed)
	var candidate string
	if filepath.IsAbs(native) {
		candidate = filepath.Clean(native)
	} else {
		candidate = filepath.Join(realRoot, native)
	}

	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(realRoot, resolved)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("%w: path escapes root", errUnsafeLocalPath)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%w: target is not a regular file", errUnsafeLocalPath)
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	matched := false
	for _, allowed := range allowedExts {
		if ext == allowed {
			matched = true
			break
		}
	}
	if !matched {
		return "", "", errUnsupportedExt
	}
	return filepath.ToSlash(rel), resolved, nil
}

// ResolveSafeLocalFile validates that rawPath resolves strictly inside rootDir
// (even across symlinks) to a regular playable audio file (.wav, .mp3, .pcm).
func ResolveSafeLocalFile(rootDir, rawPath string) (relSlash, absPath string, err error) {
	return resolveSafePathWithExts(rootDir, rawPath, ".wav", ".mp3", ".pcm")
}

// localLibrary records the configured directory's identity. A replaced
// directory must be explicitly selected again before it can serve media.
type localLibrary struct {
	dir  string
	info os.FileInfo
	err  error
}

func newLocalLibrary(dir string) localLibrary {
	realDir, err := canonicalRoot(dir)
	if err != nil {
		return localLibrary{err: err}
	}
	// File.Stat captures the identity from the open handle. On Windows
	// os.Stat can defer the identity lookup until os.SameFile is called.
	dirFile, err := os.Open(realDir)
	if err != nil {
		return localLibrary{err: err}
	}
	defer dirFile.Close()
	info, err := dirFile.Stat()
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%w: root is not a directory", errUnsafeLocalPath)
	}
	return localLibrary{dir: realDir, info: info, err: err}
}

func (l localLibrary) open(rawPath string, allowedExts ...string) (string, *os.File, error) {
	if l.err != nil {
		return "", nil, l.err
	}
	if l.info == nil {
		return "", nil, errLocalRootDisabled
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return "", nil, err
	}
	if !os.SameFile(l.info, info) {
		return "", nil, fmt.Errorf("%w: media root changed", errUnsafeLocalPath)
	}
	rel, _, err := resolveSafePathWithExts(l.dir, rawPath, allowedExts...)
	if err != nil {
		return "", nil, err
	}
	f, err := root.OpenFile(filepath.FromSlash(rel), localReadFlags, 0)
	if err != nil {
		return "", nil, err
	}
	info, err = f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%w: opened file is not regular", errUnsafeLocalPath)
	}
	if err != nil {
		f.Close()
		return "", nil, err
	}
	return rel, f, nil
}

// ListLocalFiles lists playable audio files inside rootDir (optionally under relSubdir)
// without escaping rootDir via symlinks or traversal.
func ListLocalFiles(rootDir, relSubdir string) ([]LocalMediaEntry, error) {
	realRoot, err := canonicalRoot(rootDir)
	if err != nil {
		return nil, err
	}
	scanRoot := realRoot
	if strings.TrimSpace(relSubdir) != "" {
		if strings.ContainsRune(relSubdir, 0) {
			return nil, errUnsafeLocalPath
		}
		native := filepath.FromSlash(strings.TrimSpace(relSubdir))
		if filepath.IsAbs(native) {
			return nil, errUnsafeLocalPath
		}
		joined, err := filepath.EvalSymlinks(filepath.Join(realRoot, native))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(realRoot, joined)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, errUnsafeLocalPath
		}
		info, err := os.Stat(joined)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: target is not a directory", errUnsafeLocalPath)
		}
		scanRoot = joined
	}

	var entries []LocalMediaEntry
	err = filepath.WalkDir(scanRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if len(entries) >= maxLocalMediaFiles {
			return filepath.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, _, err := ResolveSafeLocalFile(realRoot, p)
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		entries = append(entries, LocalMediaEntry{
			RelPath:   rel,
			Name:      strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel)),
			Ext:       strings.ToLower(filepath.Ext(rel)),
			SizeBytes: info.Size(),
		})
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelPath < entries[j].RelPath
	})
	return entries, nil
}

// ParseLocalPlaylist reads a bounded .m3u/.m3u8 playlist inside rootDir and validates
// every referenced local media track strictly against rootDir.
func ParseLocalPlaylist(rootDir, rawPlaylistPath string) ([]TrackMetadata, error) {
	return newLocalLibrary(rootDir).parsePlaylist(rawPlaylistPath)
}

func (l localLibrary) parsePlaylist(rawPlaylistPath string) ([]TrackMetadata, error) {
	relPlaylist, f, err := l.open(rawPlaylistPath, ".m3u", ".m3u8")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxLocalPlaylistBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLocalPlaylistBytes {
		return nil, errors.New("playlist file exceeds size limit")
	}

	baseRelDir := path.Dir(relPlaylist)
	var tracks []TrackMetadata
	pendingTitle := ""
	scanner := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-") {
			return nil, errors.New("HLS playlists are not supported by the local media library")
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			if idx := strings.IndexByte(line, ','); idx >= 0 {
				pendingTitle = strings.TrimSpace(line[idx+1:])
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if len(tracks) >= maxLocalPlaylistEntries {
			break
		}
		candidate := filepath.ToSlash(line)
		if baseRelDir != "." && !filepath.IsAbs(filepath.FromSlash(candidate)) {
			candidate = path.Join(baseRelDir, candidate)
		}
		relFile, _, err := ResolveSafeLocalFile(l.dir, candidate)
		if err != nil {
			pendingTitle = ""
			continue
		}
		title := pendingTitle
		if title == "" {
			title = strings.TrimSuffix(path.Base(relFile), path.Ext(relFile))
		}
		pendingTitle = ""
		tracks = append(tracks, TrackMetadata{
			URL:       localURLScheme + relFile,
			LocalPath: relFile,
			Title:     title,
			Type:      "local",
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return tracks, nil
}
