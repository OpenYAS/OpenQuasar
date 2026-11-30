package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const yassPath = "third_party/yass"
const yassModule = "github.com/OpenYAS/yass"

var yassCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

func checkPinnedYASS(root string) error {
	sdk := filepath.Join(root, filepath.FromSlash(yassPath))
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return strings.TrimSpace(string(data))
	}
	pin := read(filepath.Join(root, "YASS_REVISION"))
	if !yassCommitPattern.MatchString(pin) {
		return fmt.Errorf("missing or invalid YASS_REVISION")
	}
	version := read(filepath.Join(sdk, "VERSION"))
	if version == "" {
		return fmt.Errorf("YASS sources are missing: run git submodule update --init --recursive or use the release source archive")
	}
	sdkMod := strings.Fields(read(filepath.Join(sdk, "go.mod")))
	if len(sdkMod) < 2 || sdkMod[0] != "module" || sdkMod[1] != yassModule {
		return fmt.Errorf("unexpected YASS module in %s", yassPath)
	}
	rootMod := read(filepath.Join(root, "go.mod"))
	required := false
	for _, line := range strings.Split(rootMod, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == yassModule && fields[1] == "v"+version {
			required = true
		}
	}
	if !required || !strings.Contains(rootMod, "replace "+yassModule+" => ./"+yassPath) {
		return fmt.Errorf("go.mod does not select the pinned YASS release v%s", version)
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); os.IsNotExist(err) {
		return nil // The release source archive already includes the pinned contents.
	} else if err != nil {
		return err
	}
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	entry, err := git(root, "ls-tree", "HEAD", "--", yassPath)
	if err != nil || entry != "160000 commit "+pin+"\t"+yassPath {
		return fmt.Errorf("OpenQuasar gitlink does not match YASS_REVISION")
	}
	if _, err := os.Lstat(filepath.Join(sdk, ".git")); err != nil {
		return fmt.Errorf("YASS submodule is not initialized: %w", err)
	}
	sdkHead, err := git(sdk, "rev-parse", "HEAD")
	if err != nil || sdkHead != pin {
		return fmt.Errorf("YASS checkout does not match %s: run git submodule update --init --recursive", pin)
	}
	status, err := git(sdk, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return fmt.Errorf("YASS submodule requires a clean checkout")
	}
	return nil
}
