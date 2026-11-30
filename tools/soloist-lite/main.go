// soloist-lite inspects ELF files without loading them and assembles a local
// runtime from an operator-provided Soloist executable and library directory.
package main

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type inventory struct {
	Path        string              `json:"path"`
	SHA256      string              `json:"sha256"`
	Bytes       int64               `json:"bytes"`
	Class       string              `json:"class"`
	Machine     string              `json:"machine"`
	Interpreter string              `json:"interpreter,omitempty"`
	Needed      []string            `json:"needed,omitempty"`
	Runpath     []string            `json:"runpath,omitempty"`
	Rpath       []string            `json:"rpath,omitempty"`
	Versions    map[string][]string `json:"version_needs,omitempty"`
}

func inspect(path string) (inventory, error) {
	size, digest, err := fileIdentity(path)
	if err != nil {
		return inventory{}, err
	}
	f, err := elf.Open(path)
	if err != nil {
		return inventory{}, err
	}
	defer f.Close()
	item := inventory{Path: path, SHA256: digest, Bytes: size, Class: f.Class.String(), Machine: f.Machine.String()}
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(p.Open(), 4097))
		if err != nil || len(raw) == 0 || len(raw) > 4096 || raw[len(raw)-1] != 0 {
			return inventory{}, errors.New("invalid ELF interpreter")
		}
		item.Interpreter = strings.TrimRight(string(raw), "\x00")
		break
	}
	if f.SectionByType(elf.SHT_DYNAMIC) == nil {
		return item, nil
	}
	if item.Needed, err = f.ImportedLibraries(); err != nil {
		return inventory{}, err
	}
	if item.Runpath, err = f.DynString(elf.DT_RUNPATH); err != nil {
		return inventory{}, err
	}
	if item.Rpath, err = f.DynString(elf.DT_RPATH); err != nil {
		return inventory{}, err
	}
	needs, err := f.DynamicVersionNeeds()
	if err != nil {
		return inventory{}, err
	}
	item.Versions = make(map[string][]string)
	for _, lib := range needs {
		for _, need := range lib.Needs {
			item.Versions[lib.Name] = append(item.Versions[lib.Name], need.Dep)
		}
		slices.Sort(item.Versions[lib.Name])
	}
	return item, nil
}

func fileIdentity(path string) (int64, string, error) {
	in, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	stat, err := in.Stat()
	if err != nil {
		return 0, "", err
	}
	if !stat.Mode().IsRegular() {
		return 0, "", errors.New("expected a regular file")
	}
	hash := sha256.New()
	count, err := io.Copy(hash, in)
	return count, hex.EncodeToString(hash.Sum(nil)), err
}

func run(args []string, output io.Writer) error {
	if len(args) < 2 {
		return errors.New("usage: soloist-lite inspect ELF... | bundle [options] | verify DIRECTORY")
	}
	switch args[0] {
	case "inspect":
		var result []inventory
		for _, path := range args[1:] {
			item, err := inspect(path)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			result = append(result, item)
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	case "bundle":
		flags := flag.NewFlagSet("bundle", flag.ContinueOnError)
		cfg := bundleConfig{}
		flags.StringVar(&cfg.binary, "soloist", "", "official Soloist ELF")
		flags.StringVar(&cfg.libs, "libs", "", "curated directory containing matching glibc and apulse libraries")
		flags.StringVar(&cfg.output, "out", "", "new local output directory")
		flags.StringVar(&cfg.arch, "arch", "", "arm32 or arm64")
		flags.StringVar(&cfg.notices, "notices", "", "directory with applicable third-party notices")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected bundle argument")
		}
		return buildBundle(cfg)
	case "verify":
		if len(args) != 2 {
			return errors.New("verify needs one bundle directory")
		}
		return verifyBundle(args[1])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// resolveInside permits SONAME symlinks in a curated input, but materializes only
// files resolved within that same directory.
func resolveInside(root, rel string) (string, error) {
	if !filepath.IsLocal(filepath.FromSlash(rel)) || strings.Contains(rel, "\\") {
		return "", fmt.Errorf("invalid bundle path %q", rel)
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	inside, err := filepath.Rel(resolvedRoot, path)
	if err != nil || !filepath.IsLocal(inside) {
		return "", fmt.Errorf("file %q escapes its input directory", rel)
	}
	return path, nil
}
