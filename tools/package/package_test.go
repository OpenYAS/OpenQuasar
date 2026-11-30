package main

// Тесты безопасной упаковки: отрицательная проверка (запрещённые файлы не
// должны попадать в архив) на синтетическом дереве и на реальном корне
// репозитория. Пользовательские файлы на диске не удаляются и содержательно
// не читаются.

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTempRepo создаёт минимальное дерево «репозитория» с разрешёнными и
// заведомо запрещёнными файлами.
func makeTempRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Разрешённые исходники.
	write("go.mod", "module openquasar\n")
	write("README.md", "# OpenQuasar\n")
	write("CHANGELOG.md", "# Changelog\n")
	write("VERSION", "test\n")
	write("addons/soloist-lite/launch.sh", "#!/bin/sh\n")
	write("docs/archive/PROGRESS_HISTORY.md", "# History\n")
	write("docs/audit/RELEASE_READINESS_20261122.md", "# Audit\n")
	write("research/FINDINGS.md", "# Findings\n")
	write("web/package-lock.json", "{}")
	write("third_party/yass/go.mod", "module yass\n")
	write("docs/result.json", "{}")
	write("docs/CREDENTIALS.md", "Credential policy and scope")
	write("docs/security/CREDENTIAL_ROTATION.md", "Credential rotation steps")
	write("docs/credentials.local.yaml", "fixture: omitted")
	write("docs/synthetic-local-build", "\x7fELF")
	write("docs/sample", "-----BEGIN OPENSSH PRIVATE KEY-----\nfixture\n")
	write(filepath.Join("client", "main.go"), "package main\n")
	write(filepath.Join("server", "internal", "api", "api.go"), "package api\n")
	write(filepath.Join("docs", "PACKAGING.md"), "packaging docs\n")
	write(filepath.Join("deployments", "production-server.example.yaml"), "example: true\n")

	// Запрещённые: рабочие базы SQLite (в корне и в подкаталогах).
	write("openquasar.db", "sqlite-magic")
	write("openquasar.db-wal", "wal")
	write("openquasar.db-shm", "shm")
	write(filepath.Join("workspace", "station_storage.db"), "sqlite-magic")
	write(filepath.Join("server", "openquasar.db"), "sqlite-magic")
	write(filepath.Join("deployments", "backup", "snapshot.db"), "sqlite-magic")

	// Запрещённые: журналы, архивы, бинарники, секреты, токены.
	write("server.log", "logs")
	write("server.pid", "12345")
	write("server.err", "error logs")
	write("OpenQuasar.zip", "old archive with leak")
	write("soloist.exe", "binary")
	write("account_storage.dat", "user tokens")
	write("speaker_account_storage.dat", "user tokens")
	write("config.local.yaml", "token: secret")
	write(filepath.Join("deployments", "production-server.yaml"), "admin_key: secret-real-key\n")
	write(".git/HEAD", "ref: refs/heads/main")
	write("mykey.pem", "-----BEGIN PRIVATE KEY-----")
	write("session.gpr", "session")
	write(filepath.Join("client", "debug.log"), "logs")

	return root
}

func zipNames(archivePath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	names := make(map[string]bool)
	for _, f := range zr.File {
		names[f.Name] = true
	}
	return names, nil
}

// Отрицательная проверка на синтетическом дереве: ни один запрещённый файл
// не попадает в архив, разрешённые — попадают.
func TestPack_ExcludesForbiddenFiles(t *testing.T) {
	root := makeTempRepo(t)
	out := filepath.Join(t.TempDir(), "out.zip")

	res, err := Pack(root, out)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}

	names, err := zipNames(out)
	if err != nil {
		t.Fatal(err)
	}

	forbidden := []string{
		"openquasar.db", "openquasar.db-wal", "openquasar.db-shm",
		"docs/result.json", "docs/synthetic-local-build", "docs/sample", "docs/credentials.local.yaml",
		"docs/archive/PROGRESS_HISTORY.md", "docs/audit/RELEASE_READINESS_20261122.md", "research/FINDINGS.md",
		filepath.ToSlash(filepath.Join("workspace", "station_storage.db")),
		filepath.ToSlash(filepath.Join("server", "openquasar.db")),
		filepath.ToSlash(filepath.Join("deployments", "backup", "snapshot.db")),
		filepath.ToSlash(filepath.Join("deployments", "production-server.yaml")),
		".git/HEAD",
		"server.log", "server.pid", "server.err", "OpenQuasar.zip", "soloist.exe",
		"account_storage.dat", "speaker_account_storage.dat",
		"config.local.yaml", "mykey.pem", "session.gpr",
		filepath.ToSlash(filepath.Join("client", "debug.log")),
	}
	for _, f := range forbidden {
		if names[f] {
			t.Fatalf("forbidden file leaked into the archive: %s", f)
		}
	}

	allowed := []string{"go.mod", "README.md", "CHANGELOG.md", "VERSION", "web/package-lock.json", "third_party/yass/go.mod",
		"addons/soloist-lite/launch.sh",
		"docs/CREDENTIALS.md", "docs/security/CREDENTIAL_ROTATION.md",
		filepath.ToSlash(filepath.Join("client", "main.go")),
		filepath.ToSlash(filepath.Join("server", "internal", "api", "api.go")),
		filepath.ToSlash(filepath.Join("docs", "PACKAGING.md")),
		filepath.ToSlash(filepath.Join("deployments", "production-server.example.yaml")),
	}
	for _, f := range allowed {
		if !names[f] {
			t.Fatalf("allowed source file missing from the archive: %s", f)
		}
	}

	if res.Files != len(names) {
		t.Fatalf("packed count %d != archive entries %d", res.Files, len(names))
	}
	if len(res.Excluded) == 0 {
		t.Fatal("expected the exclusion log to record skipped forbidden files")
	}

	// Повторная верификация готового архива — чистая.
	violations, err := Verify(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("Verify must be clean, got violations: %v", violations)
	}
}

// Интеграционная проверка на реальном корне репозитория: архив из текущих
// исходников не содержит рабочих баз, WAL/SHM, журналов и секретов — включая
// openquasar.db* и OpenQuasar.zip, фактически лежащие в корне.
func TestPack_RealRepositoryArchiveIsClean(t *testing.T) {
	root := "../.."
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found; run from tools/package")
	}
	out := filepath.Join(t.TempDir(), "real.zip")

	res, err := Pack(root, out)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if res.Files == 0 {
		t.Fatal("expected a non-empty archive of real sources")
	}

	violations, err := Verify(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("real repository archive must be clean, violations: %v", violations)
	}

	names, err := zipNames(out)
	if err != nil {
		t.Fatal(err)
	}
	// Рабочие базы и старый архив есть на диске — их НЕ должно быть в архиве.
	for _, f := range []string{"openquasar.db", "openquasar.db-wal", "openquasar.db-shm", "OpenQuasar.zip"} {
		if names[f] {
			t.Fatalf("working file leaked into the archive: %s", f)
		}
	}
}

// Verify обязан ловить запрещённые имена, подсаженные в архив напрямую
// (самопроверка отрицательного теста).
func TestVerify_DetectsPlantedViolation(t *testing.T) {
	out := filepath.Join(t.TempDir(), "planted.zip")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"README.md", "openquasar.db", filepath.ToSlash(filepath.Join("workspace", "station_storage.db"))} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	violations, err := Verify(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 2 {
		t.Fatalf("expected 2 violations, got %v", violations)
	}
	for _, v := range violations {
		if !strings.Contains(v, ".db") {
			t.Fatalf("unexpected violation entry: %s", v)
		}
	}
}

func TestPackWithCheckoutListOmitsUntrackedFiles(t *testing.T) {
	root := makeTempRepo(t)
	out := filepath.Join(t.TempDir(), "committed.zip")
	if _, err := pack(root, out, map[string]bool{"go.mod": true}); err != nil {
		t.Fatal(err)
	}
	names, err := zipNames(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || !names["go.mod"] {
		t.Fatalf("archive contains files outside the checkout list: %v", names)
	}
}

// Содержимое разрешённого файла переносится без повреждений.
func TestPack_FileContentPreserved(t *testing.T) {
	root := makeTempRepo(t)
	out := filepath.Join(t.TempDir(), "out.zip")
	if _, err := Pack(root, out); err != nil {
		t.Fatal(err)
	}

	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "go.mod" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		_ = rc.Close()
		want, _ := os.ReadFile(filepath.Join(root, "go.mod"))
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatal("go.mod content changed during packing")
		}
		return
	}
	t.Fatal("go.mod not found in archive")
}

func TestPack_ExcludeResearchAndStandaloneYASS(t *testing.T) {
	root := "../.."
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found; run from tools/package")
	}
	oqOut := filepath.Join(t.TempDir(), "oq-no-research.zip")
	if _, err := packWithPolicy(root, oqOut, nil, defaultOpenQuasarPolicy(true)); err != nil {
		t.Fatalf("pack OpenQuasar without research: %v", err)
	}
	names, err := zipNames(oqOut)
	if err != nil {
		t.Fatal(err)
	}
	if !names["addons/soloist-lite/fetch.ps1"] || !names["CHANGELOG.md"] {
		t.Fatalf("expected addons and CHANGELOG.md in public OpenQuasar archive")
	}
	for name := range names {
		for _, prefix := range append([]string{"research/"}, publicExcludedDocPrefixes...) {
			if strings.HasPrefix(name, prefix) {
				t.Fatalf("research or historical artifact leaked when excludeResearch=true: %s", name)
			}
		}
	}
	if violations, err := verifyWithPolicy(oqOut, defaultOpenQuasarPolicy(true)); err != nil || len(violations) != 0 {
		t.Fatalf("verify no-research archive failed: violations=%v err=%v", violations, err)
	}

	tempRepo := makeTempRepo(t)
	fullTempOut := filepath.Join(t.TempDir(), "temp-with-research.zip")
	if _, err := packWithPolicy(tempRepo, fullTempOut, nil, defaultOpenQuasarPolicy(false)); err != nil {
		t.Fatalf("pack temp repo with research: %v", err)
	}
	fullTempNames, err := zipNames(fullTempOut)
	if err != nil {
		t.Fatal(err)
	}
	if !fullTempNames["research/FINDINGS.md"] || !fullTempNames["docs/archive/PROGRESS_HISTORY.md"] || !fullTempNames["docs/audit/RELEASE_READINESS_20261122.md"] {
		t.Fatalf("expected research, archive, and audit docs when excludeResearch=false")
	}
	if violations, err := verifyWithPolicy(fullTempOut, defaultOpenQuasarPolicy(false)); err != nil || len(violations) != 0 {
		t.Fatalf("verify full temp archive failed: violations=%v err=%v", violations, err)
	}

	fullOut := filepath.Join(t.TempDir(), "oq-with-research.zip")
	if _, err := packWithPolicy(root, fullOut, nil, defaultOpenQuasarPolicy(false)); err != nil {
		t.Fatalf("pack OpenQuasar with research: %v", err)
	}
	fullNames, err := zipNames(fullOut)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"research/FINDINGS.md", "docs/archive/PROGRESS_HISTORY.md"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil && !fullNames[rel] {
			t.Fatalf("expected existing %s when excludeResearch=false", rel)
		}
	}
	if violations, err := verifyWithPolicy(fullOut, defaultOpenQuasarPolicy(false)); err != nil || len(violations) != 0 {
		t.Fatalf("verify full archive failed: violations=%v err=%v", violations, err)
	}

	yassRoot := filepath.Join(root, "third_party", "yass")
	yassOut := filepath.Join(t.TempDir(), "yass-clean.zip")
	if _, err := packWithPolicy(yassRoot, yassOut, nil, yassArchivePolicy()); err != nil {
		t.Fatalf("pack standalone YASS: %v", err)
	}
	yassNames, err := zipNames(yassOut)
	if err != nil {
		t.Fatal(err)
	}
	if !yassNames["go.mod"] || !yassNames["yass.go"] || !yassNames["VERSION"] || !yassNames["CHANGELOG.md"] ||
		!yassNames["docs/VERSIONING.md"] || !yassNames["examples/ipc-monitor/main.go"] {
		t.Fatalf("expected standalone YASS root, versioning, and example files in archive, got %d entries", len(yassNames))
	}
	oqVer := strings.TrimSpace(readVersionFromDir(root))
	yassVer := strings.TrimSpace(readVersionFromDir(yassRoot))
	if yassVer == "" || yassVer == "dev" || yassVer == oqVer {
		t.Fatalf("expected independent YASS version != OpenQuasar %q, got %q", oqVer, yassVer)
	}
	for name := range yassNames {
		if strings.HasSuffix(name, ".exe") || strings.Contains(name, ".git/") || strings.Contains(name, "research/") {
			t.Fatalf("forbidden artifact in YASS archive: %s", name)
		}
	}
	if violations, err := verifyWithPolicy(yassOut, yassArchivePolicy()); err != nil || len(violations) != 0 {
		t.Fatalf("verify YASS archive failed: violations=%v err=%v", violations, err)
	}
}
