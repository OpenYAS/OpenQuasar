package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type secretRule struct {
	name string
	re   *regexp.Regexp
}

var secretRules = []secretRule{
	{name: "private-key-pem", re: regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
	{name: "spotify-api-key", re: regexp.MustCompile(`\bspak_[A-Za-z0-9]{16,}\b`)},
	{name: "yandex-oauth", re: regexp.MustCompile(`\by0__[A-Za-z0-9_-]{24,}`)},
	{name: "yandex-passport", re: regexp.MustCompile(`\bAQVN[A-Za-z0-9_-]{20,}`)},
	{name: "yandex-xtoken", re: regexp.MustCompile(`\b2:AAA:[A-Za-z0-9_-]{16,}`)},
	{name: "google-api-key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`)},
	{name: "openai-style-key", re: regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{24,}`)},
}

var syntheticMarkers = []string{
	"test", "fake", "sample", "dummy", "example", "clean", "placeholder", "redacted", "your_", "replace-with",
}

func isSyntheticMatch(match []byte) bool {
	lower := strings.ToLower(string(match))
	for _, m := range syntheticMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func isSkippedSecretScanDir(name string) bool {
	switch name {
	case ".git", "bin", "dist", "node_modules", "playwright-report", "test-results", ".zig-cache", "__pycache__", "workspace":
		return true
	}
	return false
}

func isBinaryBytes(data []byte) bool {
	if len(data) > 512 {
		data = data[:512]
	}
	return bytes.IndexByte(data, 0) >= 0
}

type secretFinding struct {
	file string
	line int
	rule string
}

func scanTreeForSecrets(root string, skipScripts bool) ([]secretFinding, error) {
	var findings []secretFinding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if isSkippedSecretScanDir(d.Name()) && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		base := strings.ToLower(filepath.Base(path))
		if ext == ".png" || ext == ".jpg" || ext == ".ico" || ext == ".woff2" || ext == ".wav" || ext == ".mp3" || ext == ".zip" {
			return nil
		}
		if skipScripts && ext == ".sh" {
			return nil
		}
		if strings.HasPrefix(base, "account_storage") || ext == ".pem" || ext == ".key" || ext == ".p12" || ext == ".session" {
			findings = append(findings, secretFinding{file: path, line: 0, rule: "forbidden-credential-file"})
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if isBinaryBytes(data) {
			return nil
		}
		// Never match self-referential pattern/test definitions inside check_secrets_test.go or packer test literals.
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == "tools/check_secrets_test.go" {
			return nil
		}

		lines := bytes.Split(data, []byte("\n"))
		for lineIdx, line := range lines {
			for _, rule := range secretRules {
				loc := rule.re.FindIndex(line)
				if loc == nil {
					continue
				}
				match := line[loc[0]:loc[1]]
				if rule.name != "private-key-pem" && isSyntheticMatch(match) {
					continue
				}
				// Allow documented example regex or Go test constructor strings containing concatenated markers.
				if rule.name == "private-key-pem" && ext == ".go" && bytes.Contains(line, []byte("PRIVATE KEY")) && bytes.Contains(line, []byte(`"`)) {
					continue
				}
				findings = append(findings, secretFinding{
					file: rel,
					line: lineIdx + 1,
					rule: rule.name,
				})
			}
		}
		return nil
	})
	return findings, err
}

func TestCheckSecrets_DetectionAndFailure(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Clean config + synthetic test placeholder must pass
	cleanFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(cleanFile, []byte("listen: 127.0.0.1:8080\noauth: y0__testOAuthTokenSample000111222333\n"), 0o644); err != nil {
		t.Fatalf("write clean: %v", err)
	}
	findings, err := scanTreeForSecrets(tmpDir, true)
	if err != nil {
		t.Fatalf("scan clean: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("clean directory falsely reported secrets: %+v", findings)
	}

	// 2. Real-looking PEM private key and Spotify API key must be flagged WITHOUT printing values
	pemFile := filepath.Join(tmpDir, "insecure_leak.txt")
	dummyPEM := "-----BEGIN " + "RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA0FakeKeyForTestingOnly\n-----END " + "RSA PRIVATE KEY-----\n"
	if err := os.WriteFile(pemFile, []byte(dummyPEM), 0o644); err != nil {
		t.Fatal(err)
	}
	spakFile := filepath.Join(tmpDir, "spak.txt")
	spakLeak := "key=" + "spak_" + "AbCdEfGh1234567890XyZ"
	if err := os.WriteFile(spakFile, []byte(spakLeak), 0o644); err != nil {
		t.Fatal(err)
	}

	findings, err = scanTreeForSecrets(tmpDir, true)
	if err != nil {
		t.Fatalf("scan dirty: %v", err)
	}
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings (PEM + spak), got %+v", findings)
	}
}

func TestCheckSecrets_RepositoryClean(t *testing.T) {
	root := filepath.Clean("..")
	findings, err := scanTreeForSecrets(root, false)
	if err != nil {
		t.Fatalf("scan repository: %v", err)
	}
	if len(findings) > 0 {
		var msgs []string
		for _, f := range findings {
			msgs = append(msgs, fmt.Sprintf("%s:%d (%s)", f.file, f.line, f.rule))
		}
		t.Fatalf("potential secret(s) detected [values redacted]:\n%s", strings.Join(msgs, "\n"))
	}
}
