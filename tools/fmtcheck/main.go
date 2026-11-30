// Command fmtcheck checks gofmt formatting while preserving checkout line endings.
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
)

func main() {
	unformatted := false
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// YASS is an independently versioned SDK checked separately in CI.
			if path == filepath.Join("third_party", "yass") {
				return filepath.SkipDir
			}
			switch entry.Name() {
			case ".git", "bin", "dist", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		source := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		formatted, err := format.Source(source)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if !bytes.Equal(source, formatted) {
			unformatted = true
			fmt.Fprintln(os.Stderr, path)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err != nil || unformatted {
		os.Exit(1)
	}
}
