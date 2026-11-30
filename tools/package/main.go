// Command package — канонический упаковщик исходников OpenQuasar в
// передаваемый ZIP-архив (релизы, аудит, публикация).
//
// ДВА РУБЕЖА ЗАЩИТЫ:
//  1. Allow-list — в архив попадают ТОЛЬКО верхнеуровневые каталоги и файлы
//     исходников из явного белого списка. Всё остальное в корне (рабочие
//     базы, локальные архивы, артефакты) не рассматривается вовсе.
//  2. Deny-list — внутри разрешённых деревьев файлы, совпавшие с шаблонами
//     пользовательских данных и секретов, пропускаются с записью в журнал
//     исключений.
//
// После сборки архив обязан проходить Verify: повторное чтение ZIP и
// отрицательная проверка каждого имени по deny-шаблонам. Ручная упаковка
// каталога внешними инструментами (проводник/IDE) запрещена политикой —
// .gitignore и .dockerignore на такие архивы не действуют.
//
// Использование:
//
//	go run ./tools/package -out OpenQuasar-v<версия>.zip
//	go run ./tools/package -out archive.zip -verify-only
//
// Пользовательские файлы на диске этим инструментом не удаляются и не
// читаются содержательно: из запрещённых файлов в архив не попадает ничего.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// allowDirs — верхнеуровневые каталоги исходников, разрешённые к упаковке.
var (
	allowDirs = []string{
		"addons", "client", "server", "sdk", "pkg", "compatibility", "docs",
		"examples", "tests", "tools", "deployments", "protocol", "web", "third_party",
		".github", "LICENSES",
		// research: только материалы исследования без проприетарных бинарников;
		// по умолчанию исключается из публичного пользовательского архива.
		"research",
	}
	yassAllowDirs = []string{"cmd", "docs", "examples", "internal", "pkg", "tests"}
)

// allowFiles — корневые файлы исходников и документации.
var (
	allowFiles = []string{
		"go.mod", "go.sum", "Makefile", "docker-compose.yml", "verify.sh",
		"LICENSE", "README.md", "CHANGELOG.md", "CONTRIBUTING.md", "SECURITY.md", "THIRD_PARTY_NOTICES.md",
		"ROADMAP.md", "PROGRESS.md", "TASKS.md", "AGENTS.md", "VERSION",
		".gitignore", ".gitattributes", ".dockerignore", ".gitmodules", "YASS_REVISION",
	}
	yassAllowFiles = []string{
		"go.mod", "go.sum", "LICENSE", "Makefile", "VERSION", "CHANGELOG.md",
		"README.md", "README.ru.md", "SNAPSHOT.md", "yass.go", "yass_test.go", ".gitignore",
		"NOTICE", "LICENSE-MIT", "THIRD_PARTY_NOTICES.md", "CONTRIBUTING.md",
	}
)

var publicExcludedDocPrefixes = []string{
	"docs/archive/",
	"docs/audit/",
	"docs/binaries/",
	"docs/knowledge/",
	"docs/original-quasar/",
	"docs/reverse-engineering/",
}

type archivePolicy struct {
	dirs             []string
	files            []string
	excludedPrefixes []string
	sdkDir           string
	sdkPrefix        string
}

func defaultOpenQuasarPolicy(excludeResearch bool) archivePolicy {
	dirs := make([]string, 0, len(allowDirs))
	for _, d := range allowDirs {
		if excludeResearch && d == "research" {
			continue
		}
		dirs = append(dirs, d)
	}
	var excluded []string
	if excludeResearch {
		excluded = append(excluded, publicExcludedDocPrefixes...)
	}
	return archivePolicy{dirs: dirs, files: allowFiles, excludedPrefixes: excluded}
}

func yassArchivePolicy() archivePolicy {
	return archivePolicy{dirs: yassAllowDirs, files: yassAllowFiles}
}

// denyPatterns — шаблоны запрещённого содержимого: рабочие базы SQLite
// (включая WAL/SHM), журналы, бинарники, локальные архивы, токены и
// приватные конфигурации. Проверяются по базовому имени файла.
var denyPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\.(oqmw|pt|pth|onnx|safetensors)$`),
	regexp.MustCompile(`(?i)^alisa_real_(male|female)\.wav$`),
	regexp.MustCompile(`(?i)\.(db|sqlite|sqlite3|db3)$`),           // openquasar.db, station_storage.db, ...
	regexp.MustCompile(`(?i)\.(db|sqlite|sqlite3|db3)-(wal|shm)$`), // SQLite WAL и shared memory
	regexp.MustCompile(`(?i)\.(log|lock|pid|err)$`),
	regexp.MustCompile(`(?i)\.(exe|dll|so|dylib|elf|test)$`),         // бинарники
	regexp.MustCompile(`(?i)\.(zip|rar|7z|tar|tar\.gz|tgz|gz|apk)$`), // архивы
	regexp.MustCompile(`(?i)\.(pem|key|crt|p12|pfx)$`),               // ключи/сертификаты
	regexp.MustCompile(`(?i)\.(dat|session|gpr|rep)$`),               // данные аккаунта/сессии
	regexp.MustCompile(`(?i)(^|[./_])account_storage`),               // account_storage*.dat
	regexp.MustCompile(`(?i)^speaker_account_storage`),
	regexp.MustCompile(`(?i)\.local\.ya?ml$`), // локальные конфиги с credentials
	regexp.MustCompile(`(?i)^soloist($|\.)`),
	regexp.MustCompile(`(?i)^(result\.json|\.env($|\.)|\.git($|[.~]))`),
	regexp.MustCompile(`(?i)^(maind|quasar_client|quasar_launcher2|led_util|metrics_collector|tcp_alsa_writer|keymaster_proxy_app)$`),
	regexp.MustCompile(`(?i)^openquasar.*\.zip$`),
	regexp.MustCompile(`(?i)^(thumbs\.db|\.ds_store)$`),
	regexp.MustCompile(`(?i)^(token|secret|credential|password)`), // файлы-секреты по имени
}

// denyDirs — каталоги, исключаемые целиком внутри разрешённых деревьев.
var denyDirs = map[string]bool{
	".git":              true,
	"backup":            true,
	".idea":             true,
	".vscode":           true,
	"workspace":         true,
	".emu_test":         true,
	".tmp_patch":        true,
	".zcode":            true,
	".zig-cache":        true,
	"__pycache__":       true,
	"bin":               true,
	"dist":              true,
	"data":              true,
	"node_modules":      true,
	"playwright-report": true,
	"test-results":      true,
}

// isDeniedName сообщает, запрещено ли базовое имя файла.
func isDeniedName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "production") && (strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml")) {
		return !strings.HasSuffix(lower, ".example.yaml") && !strings.HasSuffix(lower, ".example.yml")
	}
	for _, re := range denyPatterns {
		if re.MatchString(lower) {
			return true
		}
	}
	return false
}

func hasExcludedPrefix(rel string, policy archivePolicy, isDir bool) bool {
	rel = filepath.ToSlash(rel)
	for _, prefix := range policy.excludedPrefixes {
		if strings.HasPrefix(rel, prefix) || (isDir && rel+"/" == prefix) {
			return true
		}
	}
	return false
}

func allowedArchivePathWithPolicy(name string, policy archivePolicy) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, `\:`) {
		return false
	}
	if hasExcludedPrefix(name, policy, false) {
		return false
	}
	documentedCredentials := name == "docs/CREDENTIALS.md" || name == "docs/security/CREDENTIAL_ROTATION.md"
	for part := range strings.SplitSeq(name, "/") {
		if part != strings.TrimRight(part, " .") || denyDirs[strings.ToLower(part)] {
			return false
		}
		if isDeniedName(part) && !(documentedCredentials && part == path.Base(name)) {
			return false
		}
	}
	top, _, nested := strings.Cut(name, "/")
	allowed := policy.files
	if nested {
		allowed = policy.dirs
	}
	for _, entry := range allowed {
		if top == entry {
			return true
		}
	}
	return false
}

var privateKeyLine = regexp.MustCompile(`^-----BEGIN ([A-Z0-9]+ )*PRIVATE KEY-----`)

// inspectContent identifies binary and credential files whose names alone
// are insufficient. Code that contains a quoted test marker remains valid.
func inspectContent(src *bufio.Reader) (bool, error) {
	header, err := src.Peek(16)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	for _, magic := range []string{"\x7fELF", "MZ", "SQLite format 3\x00", "PK\x03\x04", "OQMW"} {
		if bytes.HasPrefix(header, []byte(magic)) {
			return true, nil
		}
	}
	atStart := true
	for {
		line, err := src.ReadSlice('\n')
		if atStart && privateKeyLine.Match(bytes.TrimLeft(line, "\xef\xbb\xbf \t")) {
			return true, nil
		}
		atStart = !errors.Is(err, bufio.ErrBufferFull)
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil && atStart {
			return false, err
		}
	}
}

// packResult — итог сборки архива.
type packResult struct {
	Files    int
	Excluded []string // запрещённые файлы, не попавшие в архив (только пути)
}

// Pack собирает публичный ZIP из дерева root по allow-list с deny-фильтром
// (исключая research/ и исторические/RE-архивы документации).
func Pack(root, outPath string) (packResult, error) {
	return packWithPolicy(root, outPath, nil, defaultOpenQuasarPolicy(true))
}

func pack(root, outPath string, tracked map[string]bool) (packResult, error) {
	return packWithPolicy(root, outPath, tracked, defaultOpenQuasarPolicy(true))
}

func packWithPolicy(root, outPath string, tracked map[string]bool, policy archivePolicy) (packResult, error) {
	var res packResult

	out, err := os.CreateTemp(filepath.Dir(outPath), ".oq-source-*.zip")
	if err != nil {
		return res, fmt.Errorf("create archive: %w", err)
	}
	defer os.Remove(out.Name())
	defer out.Close()
	zw := zip.NewWriter(out)

	addFile := func(absPath, relPath string, info fs.FileInfo) error {
		relPath = filepath.ToSlash(relPath)
		if tracked != nil && !tracked[relPath] {
			return nil
		}
		if !info.Mode().IsRegular() || !allowedArchivePathWithPolicy(relPath, policy) {
			res.Excluded = append(res.Excluded, relPath)
			return nil
		}
		var src io.ReadSeeker
		if name, fromSDK := strings.CutPrefix(relPath, policy.sdkPrefix); policy.sdkDir != "" && fromSDK {
			// Git's blob is authoritative even if checkout converted LF to CRLF.
			cmd := exec.Command("git", "show", "HEAD:"+name)
			cmd.Dir = policy.sdkDir
			data, err := cmd.Output()
			if err != nil {
				return fmt.Errorf("read committed YASS file %s: %w", name, err)
			}
			src = bytes.NewReader(data)
		} else {
			file, err := os.Open(absPath)
			if err != nil {
				return err
			}
			defer file.Close()
			src = file
		}
		forbidden, err := inspectContent(bufio.NewReader(src))
		if err != nil {
			return err
		}
		if forbidden {
			res.Excluded = append(res.Excluded, relPath)
			return nil
		}
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(relPath)
		hdr.Method = zip.Deflate
		dst, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			return err
		}
		res.Files++
		return nil
	}

	// 1. Корневые файлы из allow-списка.
	for _, name := range policy.files {
		abs := filepath.Join(root, name)
		info, err := os.Lstat(abs)
		if err != nil {
			continue // необязательный файл
		}
		if info.IsDir() || isDeniedName(name) {
			continue
		}
		if err := addFile(abs, name, info); err != nil {
			return res, fmt.Errorf("pack %s: %w", name, err)
		}
	}

	// 2. Каталоги из allow-списка с deny-фильтром внутри.
	for _, dir := range policy.dirs {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			if d.IsDir() {
				if denyDirs[strings.ToLower(d.Name())] || isDeniedName(d.Name()) || hasExcludedPrefix(rel, policy, true) {
					return fs.SkipDir
				}
				return nil
			}
			info, infoErr := d.Info()
			if infoErr != nil {
				return infoErr
			}
			if err := addFile(path, rel, info); err != nil {
				return fmt.Errorf("pack %s: %w", rel, err)
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return res, fmt.Errorf("walk %s: %w", dir, err)
		}
	}

	if err := zw.Close(); err != nil {
		return res, fmt.Errorf("finalize archive: %w", err)
	}
	if err := out.Close(); err != nil {
		return res, err
	}
	if violations, err := verifyWithPolicy(out.Name(), policy); err != nil {
		return res, err
	} else if len(violations) != 0 {
		return res, fmt.Errorf("archive contains %d forbidden entries", len(violations))
	}
	return res, os.Rename(out.Name(), outPath)
}

// Verify открывает готовый публичный архив и отрицательно проверяет каждое
// имя по allow/deny-политике. Возвращает список нарушений; пустой список — архив чист.
func Verify(archivePath string) ([]string, error) {
	return verifyWithPolicy(archivePath, defaultOpenQuasarPolicy(true))
}

func verifyWithPolicy(archivePath string, policy archivePolicy) ([]string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	defer zr.Close()

	var violations []string
	seen := make(map[string]bool)
	for _, f := range zr.File {
		key := strings.ToLower(path.Clean(f.Name))
		if !allowedArchivePathWithPolicy(f.Name, policy) || !f.Mode().IsRegular() || seen[key] {
			violations = append(violations, f.Name)
			continue
		}
		seen[key] = true
		src, err := f.Open()
		if err != nil {
			return nil, err
		}
		forbidden, err := inspectContent(bufio.NewReader(src))
		_ = src.Close()
		if err != nil {
			return nil, err
		}
		if forbidden {
			violations = append(violations, f.Name)
		}
	}
	return violations, nil
}

func main() {
	checkYASS := flag.Bool("check-yass", false, "verify the pinned SDK checkout")
	out := flag.String("out", "", "output archive path (default: OpenQuasar-v<VERSION>.zip next to the repository)")
	verifyOnly := flag.String("verify-only", "", "verify an existing archive and exit")
	excludeResearch := flag.Bool("exclude-research", true, "exclude research/ and historical/RE docs from OpenQuasar archive")
	includeResearch := flag.Bool("include-research", false, "include research/ and historical/RE docs in OpenQuasar archive")
	yassOnly := flag.Bool("yass", false, "pack and verify standalone YASS SDK source archive (third_party/yass)")
	flag.Parse()

	root := repositoryRoot()
	if *verifyOnly == "" {
		if err := checkPinnedYASS(root); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
	}
	if *checkYASS {
		return
	}
	tracked, err := checkoutFiles(root)
	if err == nil && tracked != nil && tracked[yassPath] && *verifyOnly == "" {
		var sdkFiles map[string]bool
		sdkFiles, err = checkoutFiles(filepath.Join(root, filepath.FromSlash(yassPath)))
		if err == nil {
			for name := range sdkFiles {
				tracked[yassPath+"/"+name] = true
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
	packRoot := root
	version := strings.TrimSpace(readVersion())
	policy := defaultOpenQuasarPolicy(*excludeResearch && !*includeResearch)
	if *yassOnly {
		packRoot = filepath.Join(root, "third_party", "yass")
		version = strings.TrimSpace(readVersionFromDir(packRoot))
		policy = yassArchivePolicy()
		if *verifyOnly != "" {
			checkWithPolicy(*verifyOnly, policy)
			return
		}
		if *out == "" {
			*out = fmt.Sprintf("YASS-v%s-source.zip", version)
		}
		if tracked != nil {
			yassTracked := make(map[string]bool)
			for k := range tracked {
				if rel, ok := strings.CutPrefix(k, "third_party/yass/"); ok {
					yassTracked[rel] = true
				}
			}
			tracked = yassTracked
		}
	} else {
		if *verifyOnly != "" {
			checkWithPolicy(*verifyOnly, policy)
			return
		}
		if *out == "" {
			*out = fmt.Sprintf("OpenQuasar-v%s-source.zip", version)
		}
	}

	if tracked != nil {
		policy.sdkDir = filepath.Join(root, filepath.FromSlash(yassPath))
		if !*yassOnly {
			policy.sdkPrefix = yassPath + "/"
		}
	}

	fmt.Printf("===> Packing clean source archive: %s\n", *out)
	res, err := packWithPolicy(packRoot, *out, tracked, policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
	for _, ex := range res.Excluded {
		fmt.Printf("     excluded: %s\n", ex)
	}
	fmt.Printf("===> Packed %d files. Verifying...\n", res.Files)
	checkWithPolicy(*out, policy)
	fmt.Printf("===> Archive is clean: %s\n", *out)
}

// checkoutFiles limits packaging a Git checkout to committed file paths.
func checkoutFiles(root string) (map[string]bool, error) {
	if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil // unpacked source distribution
		}
		return nil, err
	}
	diff := exec.Command("git", "diff", "--quiet", "HEAD", "--")
	diff.Dir = root
	if err := diff.Run(); err != nil {
		return nil, errors.New("source archive requires a checkout with unchanged tracked files")
	}
	list := exec.Command("git", "ls-files", "--cached", "-z")
	list.Dir = root
	b, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("list committed files: %w", err)
	}
	tracked := make(map[string]bool)
	for name := range strings.SplitSeq(string(b), "\x00") {
		tracked[name] = true
	}
	return tracked, nil
}

func checkWithPolicy(archivePath string, policy archivePolicy) {
	violations, err := verifyWithPolicy(archivePath, policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: verify: %v\n", err)
		os.Exit(1)
	}
	if len(violations) > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: archive contains forbidden files:")
		for _, v := range violations {
			fmt.Fprintf(os.Stderr, "  - %s\n", v)
		}
		os.Exit(1)
	}
	fmt.Println("===> Verification passed: no forbidden files.")
}

// repositoryRoot находит корень репозитория: переменная OQ_REPO_ROOT имеет
// приоритет, иначе — текущий каталог (Makefile и CI вызывают из корня).
func repositoryRoot() string {
	if env := os.Getenv("OQ_REPO_ROOT"); env != "" {
		return env
	}
	return "."
}

func readVersion() string {
	return readVersionFromDir(repositoryRoot())
}

func readVersionFromDir(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "VERSION"))
	if err != nil {
		return "dev"
	}
	return string(b)
}
