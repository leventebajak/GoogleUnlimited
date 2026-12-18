// Package app knows the install folder and the files in it: gphotos.db,
// gotohp.config, watch_dirs.txt and watcher_state.json, all next to the
// executable as in the script versions (portable install).
package app

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Paths are the files of one installation.
type Paths struct {
	Home      string
	DB        string
	Config    string // gotohp.config in use
	WatchDirs string
	State     string
	Lock      string
}

// ResolveHome returns override (when set) or the folder holding the executable.
func ResolveHome(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Dir(exe), nil
}

// For returns the paths of the installation in home.
func For(home string) Paths {
	return Paths{
		Home:      home,
		DB:        filepath.Join(home, "gphotos.db"),
		Config:    ConfigPath(home),
		WatchDirs: filepath.Join(home, "watch_dirs.txt"),
		State:     filepath.Join(home, "watcher_state.json"),
		Lock:      filepath.Join(home, ".watcher.lock"),
	}
}

// ConfigPath picks gotohp.config: the one in the install folder if present
// (portable, as the scripts use), else gotohp's own default location if that
// exists, else a new one in the install folder.
func ConfigPath(home string) string {
	local := filepath.Join(home, "gotohp.config")
	if _, err := os.Stat(local); err == nil {
		return local
	}
	if dir, err := os.UserConfigDir(); err == nil {
		def := filepath.Join(dir, "gotohp", "gotohp.config")
		if _, err := os.Stat(def); err == nil {
			return def
		}
	}
	return local
}

var (
	reBrace   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	reDollar  = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)
	rePercent = regexp.MustCompile(`%([^%]+)%`)
)

// ExpandPath expands %VAR%, $VAR, ${VAR} and a leading ~ in a watch_dirs.txt
// line. Unknown variables are left as written; nothing is ever executed. Both
// syntaxes work on every OS, so one watch_dirs.txt can serve a dual-boot install.
func ExpandPath(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	home, _ := os.UserHomeDir()
	if home != "" && (s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`)) {
		s = home + s[1:]
	}
	repl := func(re *regexp.Regexp) {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			name := re.FindStringSubmatch(m)[1]
			if v, ok := lookupEnv(name); ok {
				return v
			}
			return m
		})
	}
	repl(rePercent)
	repl(reBrace)
	repl(reDollar)
	return s
}

func lookupEnv(name string) (string, bool) {
	if v, ok := os.LookupEnv(name); ok {
		return v, true
	}
	if runtime.GOOS == "windows" { // environment names are case-insensitive there
		for _, kv := range os.Environ() {
			if i := strings.IndexByte(kv, '='); i > 0 && strings.EqualFold(kv[:i], name) {
				return kv[i+1:], true
			}
		}
	}
	return "", false
}

// ReadWatchFile returns the entries of watch_dirs.txt (expanded, comments and
// blank lines removed) and whether the file exists.
func ReadWatchFile(path string) ([]string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		out = append(out, ExpandPath(t))
	}
	return out, true
}

// WriteWatchFile saves the folder list (the format WatchAndUpload.ps1 writes).
func WriteWatchFile(path string, dirs []string) error {
	var b strings.Builder
	b.WriteString("# GoogleUnlimited Watched Folders\n")
	b.WriteString("# Add one folder path per line. Photos and videos in these folders are automatically backed up.\n")
	for _, d := range dirs {
		if strings.TrimSpace(d) != "" {
			b.WriteString(strings.TrimSpace(d) + "\n")
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// Configured is the folder list as the folder manager shows it: watch_dirs.txt
// entries when the file exists, otherwise the existing default folders.
func Configured(p Paths) (dirs []string, custom bool) {
	if lines, ok := ReadWatchFile(p.WatchDirs); ok {
		return unique(lines), true
	}
	return DefaultDirs(), false
}

// WatchDirs is the list a watcher run uses: configured folders plus extra ones
// given on the command line, existing folders only, without duplicates.
func WatchDirs(p Paths, extra []string) []string {
	dirs, custom := Configured(p)
	for _, e := range extra {
		if strings.TrimSpace(e) != "" {
			dirs = append(dirs, ExpandPath(e))
		}
	}
	var out []string
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
			out = append(out, abs)
		}
	}
	out = unique(out)
	if len(out) == 0 && !custom && len(extra) == 0 && runtime.GOOS != "windows" {
		// macOS/Linux: if none of the defaults exist, create and watch ~/Pictures
		if home, err := os.UserHomeDir(); err == nil {
			pics := filepath.Join(home, "Pictures")
			if os.MkdirAll(pics, 0o755) == nil {
				out = append(out, pics)
			}
		}
	}
	return out
}

func unique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		k := filepath.Clean(d)
		if runtime.GOOS == "windows" {
			k = strings.ToLower(k)
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, d)
	}
	return out
}

// Resolve expands and absolutises a folder typed by the user.
func Resolve(dir string) string {
	d := ExpandPath(dir)
	if abs, err := filepath.Abs(d); err == nil {
		d = abs
	}
	return d
}

// SameDir compares folder paths (case-insensitively on Windows).
func SameDir(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// StandardFolder is a well-known user folder offered in the folder manager.
type StandardFolder struct {
	Key, Label, Path string
}

func existingDirs(cands []string) []string {
	var out []string
	for _, c := range cands {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			out = append(out, c)
		}
	}
	return unique(out)
}
