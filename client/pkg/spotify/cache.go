package spotify

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type cacheFile struct {
	path    string
	size    int64
	modTime time.Time
}

// enforceCacheLimit applies a best-effort size target before launching or after
// joining the managed Soloist process. Modification time only orders eviction.
func enforceCacheLimit(cacheDir, dataDir string, limitMB int, lg *log.Logger) {
	if limitMB <= 0 || strings.TrimSpace(cacheDir) == "" || strings.TrimSpace(dataDir) == "" {
		return
	}
	cleanCache, err := filepath.EvalSymlinks(cacheDir)
	if err != nil {
		return
	}
	cleanData, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return
	}
	cleanCache, err = filepath.Abs(cleanCache)
	if err != nil {
		return
	}
	cleanData, err = filepath.Abs(cleanData)
	if err != nil {
		return
	}
	if isSameOrUnder(cleanCache, cleanData) || isSameOrUnder(cleanData, cleanCache) {
		if lg != nil {
			lg.Printf("[spotify] skipping cache pruning: cache_dir %q overlaps data_dir %q", cleanCache, cleanData)
		}
		return
	}
	root, err := os.OpenRoot(cleanCache)
	if err != nil {
		return
	}
	defer root.Close()
	cacheInfo, err := root.Stat(".")
	if err != nil {
		return
	}
	dataInfo, err := os.Stat(cleanData)
	if err != nil || !dataInfo.IsDir() || os.SameFile(cacheInfo, dataInfo) {
		return
	}

	limitBytes := int64(limitMB) << 20
	var files []cacheFile
	var dirs []string
	var total int64

	_ = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path != "." {
				dirs = append(dirs, path)
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, cacheFile{
			path:    path,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
		return nil
	})

	if total <= limitBytes {
		return
	}

	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.Before(files[j].modTime)
		}
		return files[i].path < files[j].path
	})

	var removed int
	var reclaimed int64
	for _, f := range files {
		if total <= limitBytes {
			break
		}
		if err := root.Remove(filepath.FromSlash(f.path)); err == nil {
			total -= f.size
			reclaimed += f.size
			removed++
		}
	}

	// Remove empty cache subdirectories bottom-up without touching cleanCache root.
	sort.Slice(dirs, func(i, j int) bool {
		return len(dirs[i]) > len(dirs[j])
	})
	for _, dir := range dirs {
		_ = root.Remove(filepath.FromSlash(dir))
	}

	if removed > 0 && lg != nil {
		lg.Printf("[spotify] pruned cache %s: removed %d file(s) (%d bytes), kept %d bytes (limit %d MB)",
			cleanCache, removed, reclaimed, total, limitMB)
	}
}

func isSameOrUnder(path, root string) bool {
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
