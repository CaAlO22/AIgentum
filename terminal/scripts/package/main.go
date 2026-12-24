// Command package builds the AIgentum Terminal and AIgentum Full distribution
// packages and self-extracting installers.
//
// Usage (from terminal/):
//
//	go run ./scripts/package              # both editions for current OS/arch
//	go run ./scripts/package --all        # both editions for windows/linux amd64
//	go run ./scripts/package --goos linux --goarch amd64
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/terminal/internal/install"
)

const defaultVersion = install.DefaultVersion

func runtimeGOOS() string   { return runtime.GOOS }
func runtimeGOARCH() string { return runtime.GOARCH }

// Target identifies one (edition, GOOS, GOARCH) build.
type Target struct {
	Edition string
	GOOS    string
	GOARCH  string
}

// Options configures Build. Zero values fall back to repository defaults.
type Options struct {
	TerminalDir string
	RootDir     string
	DistDir     string
	BuildDir    string
	Version     string
	All         bool
	GOOS        string
	GOARCH      string
	Editions    []string // subset of terminal/full; default both
	Targets     []Target // explicit targets override All/GOOS/GOARCH/Editions

	// Optional prebuilt (or stub) binaries for tests / custom packaging.
	AgBinary      string
	AghBinary     string
	AgCoreBinary  string
	RuntimeDir    string            // runtime dir applied to all targets unless overridden in RuntimeDirs
	RuntimeDirs   map[string]string // per-GOOS runtime dir override ("windows", "linux")
	SkipSelfCheck bool
	KeepStaging   bool
}

// Artifact describes a produced self-extracting installer and its checksum file.
type Artifact struct {
	Edition       string `json:"edition"`
	Version       string `json:"version"`
	GOOS          string `json:"goos"`
	Arch          string `json:"arch"`
	Path          string `json:"path"`
	Name          string `json:"name"`
	SHA256        string `json:"sha256"`
	SHA256Path    string `json:"sha256_path"`
	Size          int64  `json:"size"`
	PayloadSHA256 string `json:"payload_sha256"`
	StagingDir    string `json:"staging_dir,omitempty"`
	PkgBuildDir   string `json:"pkg_build_dir,omitempty"`
}

func targetsFor(opts Options) ([]Target, error) {
	if len(opts.Targets) > 0 {
		out := make([]Target, 0, len(opts.Targets))
		for _, t := range opts.Targets {
			ed := install.NormalizeEdition(t.Edition)
			if ed != install.EditionTerminal && ed != install.EditionFull {
				return nil, fmt.Errorf("无效 target edition %q", t.Edition)
			}
			if t.GOOS == "" || t.GOARCH == "" {
				return nil, fmt.Errorf("target GOOS/GOARCH 不能为空: %+v", t)
			}
			out = append(out, Target{Edition: ed, GOOS: t.GOOS, GOARCH: t.GOARCH})
		}
		return out, nil
	}
	var platforms [][2]string
	if opts.All {
		platforms = [][2]string{{"windows", "amd64"}, {"linux", "amd64"}}
	} else {
		goos := opts.GOOS
		if goos == "" {
			goos = runtime.GOOS
		}
		goarch := opts.GOARCH
		if goarch == "" {
			goarch = runtime.GOARCH
		}
		platforms = [][2]string{{goos, goarch}}
	}
	eds := opts.Editions
	if len(eds) == 0 {
		eds = []string{install.EditionTerminal, install.EditionFull}
	}
	var out []Target
	for _, p := range platforms {
		for _, e := range eds {
			ed := install.NormalizeEdition(e)
			if ed != install.EditionTerminal && ed != install.EditionFull {
				return nil, fmt.Errorf("无效 edition %q", e)
			}
			out = append(out, Target{Edition: ed, GOOS: p[0], GOARCH: p[1]})
		}
	}
	return out, nil
}

// Build builds the requested packages, writes self-extracting installers and
// their .sha256 files into DistDir, and returns metadata for all artifacts.
func Build(ctx context.Context, opts Options) ([]Artifact, error) {
	termDir, err := resolveTerminalDir(opts.TerminalDir)
	if err != nil {
		return nil, err
	}
	rootDir := opts.RootDir
	if rootDir == "" {
		rootDir = filepath.Dir(termDir)
	}
	distDir := opts.DistDir
	if distDir == "" {
		distDir = filepath.Join(termDir, "dist")
	}
	buildDir := opts.BuildDir
	if buildDir == "" {
		buildDir = filepath.Join(termDir, "build", "package")
	}
	version := opts.Version
	if version == "" {
		version = defaultVersion
	}
	if strings.TrimSpace(version) == "" || strings.ContainsAny(version, `/\`) {
		return nil, fmt.Errorf("非法版本号 %q", version)
	}
	targets, err := targetsFor(opts)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 dist 目录失败: %w", err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 build 目录失败: %w", err)
	}

	// Count edition occurrences so _pkg_<edition> is used when unambiguous.
	editionCounts := map[string]int{}
	for _, t := range targets {
		editionCounts[t.Edition]++
	}

	artifacts := make([]Artifact, 0, len(targets))
	for _, t := range targets {
		select {
		case <-ctx.Done():
			return artifacts, ctx.Err()
		default:
		}
		art, err := buildOne(ctx, termDir, rootDir, distDir, buildDir, version, t, opts, editionCounts[t.Edition] > 1)
		if err != nil {
			return artifacts, fmt.Errorf("打包 %s (%s/%s) 失败: %w", t.Edition, t.GOOS, t.GOARCH, err)
		}
		artifacts = append(artifacts, art)
	}
	return artifacts, nil
}

func runtimeDirFor(opts Options, goos string) string {
	if opts.RuntimeDirs != nil && strings.TrimSpace(opts.RuntimeDirs[goos]) != "" {
		return opts.RuntimeDirs[goos]
	}
	return opts.RuntimeDir
}

func buildOne(ctx context.Context, termDir, rootDir, distDir, buildDir, version string, t Target, opts Options, multiEdition bool) (Artifact, error) {
	stagingDir := filepath.Join(buildDir, "staging", fmt.Sprintf("%s_%s_%s", t.Edition, t.GOOS, t.GOARCH))
	// Always start from a clean staging directory so removed components (e.g.
	// switching full -> terminal) never linger and trip the whitelist.
	if err := os.RemoveAll(stagingDir); err != nil {
		return Artifact{}, err
	}
	pm, err := AssembleStaging(ctx, StagingOptions{
		TerminalDir:   termDir,
		RootDir:       rootDir,
		StagingDir:    stagingDir,
		Edition:       t.Edition,
		Version:       version,
		GOOS:          t.GOOS,
		GOARCH:        t.GOARCH,
		AgBinary:      opts.AgBinary,
		AghBinary:     opts.AghBinary,
		AgCoreBinary:  opts.AgCoreBinary,
		RuntimeDir:    runtimeDirFor(opts, t.GOOS),
		SkipSelfCheck: opts.SkipSelfCheck,
	})
	if err != nil {
		return Artifact{}, err
	}
	zipBytes, err := BuildPayloadZip(stagingDir)
	if err != nil {
		return Artifact{}, fmt.Errorf("生成 payload.zip 失败: %w", err)
	}
	if _, err := install.ValidatePayload(zipBytes, install.ValidateOptions{}); err != nil {
		return Artifact{}, fmt.Errorf("payload.zip 未通过安装器校验: %w", err)
	}
	payloadSHA := install.SHA256Hex(zipBytes)

	pkgDirName := "_pkg_" + t.Edition
	if multiEdition {
		pkgDirName = fmt.Sprintf("_pkg_%s_%s_%s", t.Edition, t.GOOS, t.GOARCH)
	}
	pkgBuildDir := filepath.Join(buildDir, pkgDirName)
	if err := os.RemoveAll(pkgBuildDir); err != nil {
		return Artifact{}, err
	}

	ext := ".run"
	if t.GOOS == "windows" {
		ext = ".exe"
	}
	artifactName := fmt.Sprintf("aigentum-%s_%s_%s_%s_installer%s", t.Edition, version, t.GOOS, t.GOARCH, ext)
	outPath := filepath.Join(distDir, artifactName)

	bundle := install.Bundle{
		Edition: t.Edition,
		Version: version,
		GOOS:    t.GOOS,
		Arch:    t.GOARCH,
		SHA256:  payloadSHA,
	}
	if err := buildSelfExtractor(ctx, termDir, pkgBuildDir, zipBytes, bundle, t.GOOS, t.GOARCH, outPath); err != nil {
		return Artifact{}, err
	}
	if t.GOOS != "windows" {
		_ = os.Chmod(outPath, 0o755)
	}
	sumHex, sidecar, err := writeSHA256Sidecar(outPath)
	if err != nil {
		return Artifact{}, err
	}
	fi, err := os.Stat(outPath)
	if err != nil {
		return Artifact{}, err
	}
	art := Artifact{
		Edition:       t.Edition,
		Version:       version,
		GOOS:          t.GOOS,
		Arch:          t.GOARCH,
		Path:          outPath,
		Name:          artifactName,
		SHA256:        sumHex,
		SHA256Path:    sidecar,
		Size:          fi.Size(),
		PayloadSHA256: payloadSHA,
	}
	if pm != nil {
		_ = pm
	}
	if opts.KeepStaging || opts.BuildDir != "" {
		art.StagingDir = stagingDir
		art.PkgBuildDir = pkgBuildDir
	}
	return art, nil
}

func buildSelfExtractor(ctx context.Context, termDir, pkgBuildDir string, payload []byte, bundle install.Bundle, goos, goarch, outPath string) error {
	if err := os.MkdirAll(pkgBuildDir, 0o755); err != nil {
		return err
	}
	srcMain := filepath.Join(termDir, "cmd", "ag-install", "main.go")
	mainBytes, err := os.ReadFile(srcMain)
	if err != nil {
		return fmt.Errorf("读取 cmd/ag-install/main.go 失败: %w", err)
	}
	if err := writeFileBytes(filepath.Join(pkgBuildDir, "main.go"), mainBytes, 0o644); err != nil {
		return err
	}
	if err := writeFileBytes(filepath.Join(pkgBuildDir, "payload.zip"), payload, 0o644); err != nil {
		return err
	}
	bb, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileBytes(filepath.Join(pkgBuildDir, "bundle.json"), append(bb, '\n'), 0o644); err != nil {
		return err
	}

	goVer, _, err := parseGoMod(termDir)
	if err != nil {
		return err
	}
	// Module name MUST live inside aigentum/terminal/ so cmd/ag-install can
	// import aigentum/terminal/internal/install (Go internal visibility rule),
	// even when pkgBuildDir is a temporary directory outside the repository.
	termDirSlash := filepath.ToSlash(termDir)
	goMod := fmt.Sprintf(`module aigentum/terminal/installerbuild

go %s

require aigentum/terminal v0.0.0

replace aigentum/terminal => %s
`, goVer, termDirSlash)
	if err := writeFileBytes(filepath.Join(pkgBuildDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		return err
	}
	if sumBytes, serr := os.ReadFile(filepath.Join(termDir, "go.sum")); serr == nil {
		if err := writeFileBytes(filepath.Join(pkgBuildDir, "go.sum"), sumBytes, 0o644); err != nil {
			return err
		}
	}

	buildCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := runGoCmd(buildCtx, pkgBuildDir, goos, goarch, []string{"mod", "tidy"}); err != nil {
		return fmt.Errorf("自解压安装器 go mod tidy 失败: %w", err)
	}
	if err := runGoCmd(buildCtx, pkgBuildDir, goos, goarch, []string{"build", "-trimpath", "-ldflags", "-s -w", "-o", outPath, "."}); err != nil {
		return fmt.Errorf("编译自解压安装器失败: %w", err)
	}
	return nil
}

func runGoCmd(ctx context.Context, dir, goos, goarch string, args []string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	env := buildEnv(goos, goarch)
	// Enforce offline module resolution from the local module cache (no
	// surprise network fetches while packaging or in tests).
	next := env[:0]
	for _, e := range env {
		up := strings.ToUpper(e)
		if strings.HasPrefix(up, "GOPROXY=") || strings.HasPrefix(up, "GOSUMDB=") || strings.HasPrefix(up, "GOFLAGS=") {
			continue
		}
		next = append(next, e)
	}
	env = append(next, "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=-mod=mod")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go %s (dir=%s) 失败: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), dir, err, stdout.String(), stderr.String())
	}
	return nil
}

func writeSHA256Sidecar(filePath string) (string, string, error) {
	b, err := os.ReadFile(filePath)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(b)
	hexStr := hex.EncodeToString(sum[:])
	sidecar := filePath + ".sha256"
	content := fmt.Sprintf("%s  %s\n", hexStr, filepath.Base(filePath))
	if err := writeFileBytes(sidecar, []byte(content), 0o644); err != nil {
		return "", "", err
	}
	return hexStr, sidecar, nil
}

func main() {
	var (
		all           = flag.Bool("all", false, "cross-build all four packages (windows/linux amd64 x terminal/full)")
		goos          = flag.String("goos", runtime.GOOS, "target GOOS")
		goarch        = flag.String("goarch", runtime.GOARCH, "target GOARCH")
		edition       = flag.String("edition", "all", "edition to build: all, terminal, full")
		version       = flag.String("pkg-version", defaultVersion, "package version embedded in artifacts")
		termDir       = flag.String("terminal-dir", "", "terminal module directory (auto-detected by default)")
		rootDir       = flag.String("root-dir", "", "repository root containing go.mod and cmd/ag-cui")
		distDir       = flag.String("dist-dir", "", "output directory for installers (default <terminal>/dist)")
		buildDir      = flag.String("build-dir", "", "scratch build directory (default <terminal>/build/package)")
		agBinary      = flag.String("ag-binary", "", "optional prebuilt ag binary path (skips go build ./cmd/ag)")
		aghBinary     = flag.String("agh-binary", "", "optional prebuilt agh binary path")
		agCoreBinary  = flag.String("ag-core-binary", "", "optional prebuilt ag-core binary path")
		runtimeDir    = flag.String("runtime-dir", "", "patched terminal runtime dir (applies to all targets unless overridden)")
		runtimeDirWin = flag.String("runtime-dir-windows", "", "patched Windows terminal runtime dir override")
		runtimeDirLin = flag.String("runtime-dir-linux", "", "patched Linux terminal runtime dir override")
		skipSelfCheck = flag.Bool("skip-self-check", false, "skip native `agh --help` self-check")
		keepStaging   = flag.Bool("keep-staging", false, "record staging paths in JSON output")
		jsonOut       = flag.Bool("json", false, "print artifact metadata JSON to stdout")
	)
	flag.Parse()

	// `go run ./scripts/package version` prints the default version cleanly.
	if flag.NArg() == 1 && flag.Arg(0) == "version" {
		fmt.Println(defaultVersion)
		return
	}
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "未知参数: %v\n", flag.Args())
		os.Exit(2)
	}

	var eds []string
	switch strings.ToLower(strings.TrimSpace(*edition)) {
	case "all", "":
		eds = nil
	case "terminal", "aigentum-terminal":
		eds = []string{install.EditionTerminal}
	case "full", "aigentum-full":
		eds = []string{install.EditionFull}
	default:
		fmt.Fprintf(os.Stderr, "无效 --edition %q\n", *edition)
		os.Exit(2)
	}

	rtDirs := map[string]string{}
	if strings.TrimSpace(*runtimeDirWin) != "" {
		rtDirs["windows"] = *runtimeDirWin
	}
	if strings.TrimSpace(*runtimeDirLin) != "" {
		rtDirs["linux"] = *runtimeDirLin
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	arts, err := Build(ctx, Options{
		TerminalDir:   *termDir,
		RootDir:       *rootDir,
		DistDir:       *distDir,
		BuildDir:      *buildDir,
		Version:       *version,
		All:           *all,
		GOOS:          *goos,
		GOARCH:        *goarch,
		Editions:      eds,
		AgBinary:      *agBinary,
		AghBinary:     *aghBinary,
		AgCoreBinary:  *agCoreBinary,
		RuntimeDir:    *runtimeDir,
		RuntimeDirs:   rtDirs,
		SkipSelfCheck: *skipSelfCheck,
		KeepStaging:   *keepStaging,
	})
	for _, a := range arts {
		fmt.Fprintf(os.Stderr, "[完成] %s (%d bytes) sha256=%s\n", a.Path, a.Size, a.SHA256)
	}
	if err != nil {
		var execErr *exec.ExitError
		_ = execErr
		fmt.Fprintf(os.Stderr, "[打包失败] %v\n", err)
		if !errors.Is(err, context.Canceled) {
			os.Exit(1)
		}
		os.Exit(1)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(arts)
	} else {
		for _, a := range arts {
			fmt.Println(a.Path)
		}
	}
}
