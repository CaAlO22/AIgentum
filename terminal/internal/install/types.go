package install

import (
	"fmt"
	"strings"
	"time"
)

const (
	ProductName            = "AIgentum Terminal"
	AppUserModelID         = "AIgentum.Terminal"
	EditionTerminal        = "terminal"
	EditionFull            = "full"
	DefaultVersion         = "0.1.0"
	StateFileName          = "install-state.json"
	PointerFileName        = "aigentum-managed.json"
	PackageManifestName    = "install-manifest.json"
	DesktopFileName        = "aigentum-terminal.desktop"
	ShortcutName           = "AIgentum Terminal.lnk"
	UninstallShortcutName  = "Uninstall AIgentum Terminal.lnk"
	LinuxUninstallScript   = "ag-uninstall-aigentum"
	IconFileName           = "aigentum.svg"
	IconICOFileName        = "aigentum.ico"
	UninstallRegistryKey   = `Software\Microsoft\Windows\CurrentVersion\Uninstall\AIgentum Terminal`
	AppPathsRegistryKey    = `Software\Microsoft\Windows\CurrentVersion\App Paths\ag.exe`
	EnvironmentRegistryKey = `Environment`
	SimEnvFileName         = "env.json"
	DefaultMaxFileSize     = int64(512 << 20)
	DefaultMaxTotalSize    = int64(2 << 30)
	DefaultMaxEntries      = 2000
)

// Bundle is the embedded bundle.json metadata describing payload.zip.
type Bundle struct {
	Edition string `json:"edition"`
	Version string `json:"version"`
	GOOS    string `json:"goos"`
	Arch    string `json:"arch"`
	SHA256  string `json:"sha256"`
}

// NormalizeEdition maps aigentum-terminal / terminal to terminal, etc.
func NormalizeEdition(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "aigentum-")
	switch s {
	case "full", "aigentum-full":
		return EditionFull
	case "terminal", "", "aigentum-terminal":
		return EditionTerminal
	default:
		return s
	}
}

// Options configures Install or Uninstall. All path overrides default to
// isolated locations whenever SimRoot is non-empty.
type Options struct {
	Payload       []byte
	Bundle        Bundle
	Prefix        string
	BinDir        string
	AppDir        string
	UninstallDir  string
	SimRoot       string
	GOOS          string // target OS convention; defaults to runtime.GOOS
	Arch          string
	HomeDir       string // override home directory for default paths
	LocalAppData  string // override %LOCALAPPDATA% for default Windows paths
	AppData       string // override %APPDATA% for Start Menu default
	PayloadSHA256 string // optional expected hex digest of Payload

	// Uninstall-only / general knobs
	SkipDepsProbe bool
	// SkipContextMenu 为 true 时 Windows 安装不注册资源管理器右键菜单，并清理
	// 本安装器以前注册过的菜单项（默认注册）。
	SkipContextMenu bool
	// LookPath overrides exec.LookPath for host dependency probing in tests.
	LookPath func(string) (string, error)

	MaxFileSize  int64
	MaxTotalSize int64
	MaxEntries   int
	Now          func() time.Time
}

// Result is emitted as JSON when --json is passed (and returned by Install/Uninstall).
type Result struct {
	OK                bool     `json:"ok"`
	Edition           string   `json:"edition"`
	Version           string   `json:"version"`
	Action            string   `json:"action,omitempty"`
	Files             []string `json:"files"`
	Commands          []string `json:"commands"`
	AppEntry          string   `json:"app_entry"`
	PathEntry         string   `json:"path_entry"`
	Conflicts         []string `json:"conflicts"`
	RemovedComponents []string `json:"removed_components"`
	Warnings          []string `json:"warnings"`
	Prefix            string   `json:"prefix,omitempty"`
	BinDir            string   `json:"bin_dir,omitempty"`
	PreservedPaths    []string `json:"preserved_paths,omitempty"`
	Error             string   `json:"error,omitempty"`
}

func newResult(action string, opts Options, edition, version string) *Result {
	if edition == "" {
		edition = EditionTerminal
	}
	if version == "" {
		version = DefaultVersion
	}
	return &Result{
		OK:                false,
		Edition:           NormalizeEdition(edition),
		Version:           version,
		Action:            action,
		Files:             []string{},
		Commands:          []string{},
		AppEntry:          "",
		PathEntry:         "",
		Conflicts:         []string{},
		RemovedComponents: []string{},
		Warnings:          []string{},
	}
}

// Manifest is the installation state recorded by this installer on disk.
type Manifest struct {
	SchemaVersion  int            `json:"schema_version"`
	Product        string         `json:"product"`
	Edition        string         `json:"edition"`
	Version        string         `json:"version"`
	GOOS           string         `json:"goos"`
	Arch           string         `json:"arch"`
	Prefix         string         `json:"prefix"`
	BinDir         string         `json:"bin_dir"`
	AppDir         string         `json:"app_dir,omitempty"`
	UninstallDir   string         `json:"uninstall_dir,omitempty"`
	AppEntry       string         `json:"app_entry,omitempty"`
	UninstallEntry string         `json:"uninstall_entry,omitempty"`
	PathEntry      string         `json:"path_entry,omitempty"`
	PathAdded      bool           `json:"path_added"`
	Files          []string       `json:"files"`
	Commands       []string       `json:"commands"`
	RegistryKey    string         `json:"registry_key,omitempty"`
	RegistryValues map[string]any `json:"registry_values,omitempty"`
	InstalledAt    string         `json:"installed_at"`
}

// PackageFileEntry describes a single payload file in install-manifest.json.
type PackageFileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Role   string `json:"role"`
}

// PackageManifest is the whitelist manifest embedded inside payload.zip.
type PackageManifest struct {
	Product string             `json:"product"`
	Edition string             `json:"edition"`
	Version string             `json:"version"`
	GOOS    string             `json:"goos"`
	Arch    string             `json:"arch"`
	Files   []PackageFileEntry `json:"files"`
}

// ValidateOptions bounds accepted zip sizes during payload validation.
type ValidateOptions struct {
	MaxFileSize  int64
	MaxTotalSize int64
	MaxEntries   int
}

func (v ValidateOptions) withDefaults() ValidateOptions {
	if v.MaxFileSize <= 0 {
		v.MaxFileSize = DefaultMaxFileSize
	}
	if v.MaxTotalSize <= 0 {
		v.MaxTotalSize = DefaultMaxTotalSize
	}
	if v.MaxEntries <= 0 {
		v.MaxEntries = DefaultMaxEntries
	}
	return v
}

// ConflictError reports unmanaged files occupying command names.
type ConflictError struct {
	Paths  []string
	Detail string
}

func (e *ConflictError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return fmt.Sprintf("command conflict at %s", strings.Join(e.Paths, ", "))
}
