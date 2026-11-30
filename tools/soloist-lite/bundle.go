package main

import (
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type bundleConfig struct{ binary, libs, output, arch, notices string }

type bundleFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Version int          `json:"version"`
	Arch    string       `json:"arch"`
	Loader  string       `json:"loader"`
	Files   []bundleFile `json:"files"`
}

func checkArch(item inventory, arch string) error {
	switch arch {
	case "arm32":
		if item.Class == "ELFCLASS32" && item.Machine == "EM_ARM" {
			return nil
		}
	case "arm64":
		if item.Class == "ELFCLASS64" && item.Machine == "EM_AARCH64" {
			return nil
		}
	default:
		return errors.New("architecture must be arm32 or arm64")
	}
	return fmt.Errorf("%s: architecture mismatch (%s/%s)", item.Path, item.Class, item.Machine)
}

func buildBundle(cfg bundleConfig) error {
	if cfg.binary == "" || cfg.libs == "" || cfg.output == "" || cfg.notices == "" {
		return errors.New("bundle requires -soloist, -libs, -out and -notices")
	}
	if _, err := os.Lstat(cfg.output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("output must be a new directory")
	}
	solo, err := inspect(cfg.binary)
	if err != nil {
		return err
	}
	if err := checkArch(solo, cfg.arch); err != nil {
		return err
	}
	loader := path.Base(solo.Interpreter)
	if !strings.HasPrefix(loader, "ld-linux-") {
		return errors.New("expected a glibc dynamic loader in the executable")
	}
	files := map[string]string{"bin/soloist": cfg.binary}
	const lib = "lib64/"
	selected := map[string]inventory{}
	queue := append(append([]string{loader, "libpulse.so.0"}, solo.Needed...), "libasound.so.2")
	for i := 0; i < len(queue); i++ {
		name := queue[i]
		if _, ok := selected[name]; ok {
			continue
		}
		if !fs.ValidPath(name) || path.Base(name) != name {
			return fmt.Errorf("invalid ELF dependency %q", name)
		}
		source, err := resolveInside(cfg.libs, name)
		if err != nil {
			return fmt.Errorf("dependency %s: %w", name, err)
		}
		item, err := inspect(source)
		if err != nil {
			return err
		}
		if err := checkArch(item, cfg.arch); err != nil {
			return err
		}
		selected[name] = item
		files[lib+name] = source
		queue = append(queue, item.Needed...)
	}
	for _, consumer := range append([]inventory{solo}, slices.Collect(maps.Values(selected))...) {
		for provider, versions := range consumer.Versions {
			libItem, ok := selected[provider]
			if !ok {
				return fmt.Errorf("%s: missing version provider %s", consumer.Path, provider)
			}
			if err := checkVersions(libItem.Path, versions); err != nil {
				return err
			}
		}
	}
	count := 0
	if err := filepath.WalkDir(cfg.notices, func(file string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("notices must be regular files")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > 8<<20 {
			return fmt.Errorf("notice file too large: %s", d.Name())
		}
		relative, err := filepath.Rel(cfg.notices, file)
		if err != nil {
			return err
		}
		files["LICENSES/"+filepath.ToSlash(relative)] = file
		count++
		return nil
	}); err != nil {
		return err
	}
	if count == 0 {
		return errors.New("supply the applicable upstream license notices")
	}
	scratch, err := os.MkdirTemp(filepath.Dir(cfg.output), ".soloist-lite-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	var names []string
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	m := manifest{Version: 1, Arch: cfg.arch, Loader: lib + loader}
	for _, name := range names {
		dest := filepath.Join(scratch, filepath.FromSlash(name))
		mode := os.FileMode(0o644)
		if name == "bin/soloist" || name == m.Loader {
			mode = 0o755
		}
		if err := copyTo(files[name], dest, mode); err != nil {
			return err
		}
		size, digest, err := fileIdentity(dest)
		if err != nil {
			return err
		}
		m.Files = append(m.Files, bundleFile{Path: name, Bytes: size, SHA256: digest})
	}
	record, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(scratch, "manifest.json"), append(record, '\n'), 0o644); err != nil {
		return err
	}
	var checks strings.Builder
	for _, file := range m.Files {
		fmt.Fprintf(&checks, "%s  %s\n", file.SHA256, file.Path)
	}
	if err := os.WriteFile(filepath.Join(scratch, "checksums.sha256"), []byte(checks.String()), 0o644); err != nil {
		return err
	}
	if err := verifyBundle(scratch); err != nil {
		return err
	}
	return os.Rename(scratch, cfg.output)
}

func checkVersions(file string, required []string) error {
	f, err := elf.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	list, err := f.DynamicVersions()
	if err != nil {
		return err
	}
	for _, want := range required {
		if !slices.ContainsFunc(list, func(v elf.DynamicVersion) bool { return v.Name == want }) {
			return fmt.Errorf("%s does not provide %s", file, want)
		}
	}
	return nil
}

func copyTo(source, dest string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func verifyBundle(root string) error {
	file, err := os.Open(filepath.Join(root, "manifest.json"))
	if err != nil {
		return err
	}
	defer file.Close()
	var m manifest
	decoder := json.NewDecoder(io.LimitReader(file, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return err
	}
	if m.Version != 1 || !strings.HasPrefix(m.Loader, "lib64/ld-linux-") || len(m.Files) == 0 {
		return errors.New("invalid runtime manifest")
	}
	seen := map[string]bool{}
	for _, item := range m.Files {
		if !fs.ValidPath(item.Path) || item.Path == "." || seen[item.Path] {
			return fmt.Errorf("invalid manifest path %q", item.Path)
		}
		seen[item.Path] = true
		resolved, err := resolveInside(root, item.Path)
		if err != nil {
			return err
		}
		size, digest, err := fileIdentity(resolved)
		if err != nil || size != item.Bytes || digest != item.SHA256 {
			return fmt.Errorf("runtime file integrity failed: %s", item.Path)
		}
		if strings.HasPrefix(item.Path, "lib64/") || item.Path == "bin/soloist" {
			elfFile, err := inspect(resolved)
			if err != nil {
				return err
			}
			if err := checkArch(elfFile, m.Arch); err != nil {
				return err
			}
		}
	}
	for _, required := range []string{"bin/soloist", m.Loader, "lib64/libpulse.so.0", "lib64/libasound.so.2"} {
		if !seen[required] {
			return fmt.Errorf("runtime manifest omits %s", required)
		}
	}
	return nil
}
