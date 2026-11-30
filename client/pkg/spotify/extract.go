package spotify

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

var errRAMStorage = errors.New("soloist extraction directory is memory-backed")

// extractToFile распаковывает gz-архив в файл на постоянном носителе.
// Запись атомарная: temp-файл + rename, чтобы supervise не подхватил обрывок.
func extractToFile(gzPath, outPath string) error {
	f, err := os.Open(gzPath)
	if err != nil {
		return fmt.Errorf("spotify: open %s: %w", gzPath, err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("spotify: gzip %s: %w", gzPath, err)
	}
	defer gz.Close()

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	if err := extractionStorage(filepath.Dir(outPath)); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(outPath), ".soloist-*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	const maxBinarySize = 128 << 20
	written, err := io.Copy(out, io.LimitReader(gz, maxBinarySize+1))
	if err != nil {
		_ = out.Close()
		return fmt.Errorf("spotify: decompress %s: %w", gzPath, err)
	}
	if written == 0 || written > maxBinarySize {
		_ = out.Close()
		return fmt.Errorf("spotify: invalid decompressed ELF size: %d", written)
	}
	if err := out.Chmod(0o755); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, outPath)
}
