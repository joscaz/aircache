package discover

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// LauncherSikarugir identifies a Sikarugir macOS Wine wrapper (.app).
	LauncherSikarugir = "sikarugir"

	// LauncherCrossOver identifies a CrossOver macOS bottle.
	LauncherCrossOver = "crossover"

	// LauncherHeroic identifies a Heroic Games Launcher Wine prefix.
	LauncherHeroic = "heroic"
)

var (
	// ErrBottleNotFound is returned when no discovered bottle matches the requested name.
	ErrBottleNotFound = errors.New("bottle not found")

	// ErrAmbiguousBottle is returned when multiple discovered bottles match the requested name.
	ErrAmbiguousBottle = errors.New("ambiguous bottle name")
)

// Bottle represents a discovered macOS Wine/DXMT bottle or wrapper.
type Bottle struct {
	Name              string   `json:"name"`
	Launcher          string   `json:"launcher"`
	RootPath          string   `json:"root_path"`
	PrefixPath        string   `json:"prefix_path"`
	DXMTVersion       string   `json:"dxmt_version,omitempty"`
	CacheFiles        []string `json:"cache_files,omitempty"`
	SuggestedCacheDir string   `json:"suggested_cache_dir"`
}

// Scanner locates Sikarugir, CrossOver, and Heroic bottles and DXMT shader caches.
type Scanner struct {
	SikarugirDirs []string
	CrossOverDirs []string
	HeroicDirs    []string
	HeroicConfig  string
	DXMTCacheDirs []string
}

// DefaultScanner returns a Scanner configured with standard macOS paths under the user's home directory.
func DefaultScanner() (*Scanner, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	return NewScanner(home), nil
}

// NewScanner returns a Scanner configured with standard macOS launcher paths under homeDir.
func NewScanner(homeDir string) *Scanner {
	return &Scanner{
		SikarugirDirs: []string{
			filepath.Join(homeDir, "Applications", "Sikarugir"),
		},
		CrossOverDirs: []string{
			filepath.Join(homeDir, "Library", "Application Support", "CrossOver", "Bottles"),
		},
		HeroicDirs: []string{
			filepath.Join(homeDir, "Games", "Heroic", "Prefixes"),
		},
		HeroicConfig: filepath.Join(homeDir, "Library", "Application Support", "heroic", "GamesConfig"),
		DXMTCacheDirs: []string{
			filepath.Join(homeDir, "Library", "Caches", "dxmt"),
		},
	}
}

// Scan discovers all bottles across configured launcher roots and returns them in deterministic order.
func (s *Scanner) Scan() ([]Bottle, error) {
	var bottles []Bottle

	sikarugir, err := s.scanSikarugir()
	if err != nil {
		return nil, err
	}
	bottles = append(bottles, sikarugir...)

	crossover, err := s.scanCrossOver()
	if err != nil {
		return nil, err
	}
	bottles = append(bottles, crossover...)

	heroic, err := s.scanHeroic()
	if err != nil {
		return nil, err
	}
	bottles = append(bottles, heroic...)

	looseCaches, err := s.ScanLooseCaches()
	if err != nil {
		return nil, err
	}

	for i := range bottles {
		localCaches := findBottleCaches(bottles[i])
		subdirCaches := s.findBottleDXMTCaches(bottles[i].Name)
		bottles[i].CacheFiles = dedupeSorted(localCaches, subdirCaches, looseCaches)
	}

	sort.Slice(bottles, func(i, j int) bool {
		if bottles[i].Launcher != bottles[j].Launcher {
			return bottles[i].Launcher < bottles[j].Launcher
		}
		li, lj := strings.ToLower(bottles[i].Name), strings.ToLower(bottles[j].Name)
		if li != lj {
			return li < lj
		}
		return bottles[i].RootPath < bottles[j].RootPath
	})

	return bottles, nil
}

// ScanLooseCaches returns any top-level shaders_*.db files found in configured DXMTCacheDirs.
func (s *Scanner) ScanLooseCaches() ([]string, error) {
	var found []string
	for _, dir := range s.DXMTCacheDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read dxmt cache dir %s: %w", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if isShaderCacheFile(e.Name()) {
				found = append(found, filepath.Join(dir, e.Name()))
			}
		}
	}
	return dedupeSorted(found), nil
}

// FindByName resolves a single bottle by case-insensitive name match.
func (s *Scanner) FindByName(name string) (Bottle, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return Bottle{}, fmt.Errorf("%w: bottle name is required", ErrBottleNotFound)
	}

	bottles, err := s.Scan()
	if err != nil {
		return Bottle{}, err
	}

	var matches []Bottle
	for _, b := range bottles {
		if strings.EqualFold(b.Name, trimmed) {
			matches = append(matches, b)
		}
	}

	switch len(matches) {
	case 0:
		return Bottle{}, fmt.Errorf("%w: %q (run 'aircache detect' to list available bottles)", ErrBottleNotFound, trimmed)
	case 1:
		return matches[0], nil
	default:
		labels := make([]string, len(matches))
		for i, m := range matches {
			labels[i] = fmt.Sprintf("%s (%s)", m.Name, m.Launcher)
		}
		return Bottle{}, fmt.Errorf("%w: %q matches %d bottles: %s", ErrAmbiguousBottle, trimmed, len(matches), strings.Join(labels, ", "))
	}
}

func (s *Scanner) scanSikarugir() ([]Bottle, error) {
	var bottles []Bottle
	seen := make(map[string]struct{})

	for _, dir := range s.SikarugirDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read sikarugir dir %s: %w", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasSuffix(e.Name(), ".app") {
				continue
			}
			rootPath := filepath.Join(dir, e.Name())
			sharedSupport := filepath.Join(rootPath, "Contents", "SharedSupport")
			prefixPath := filepath.Join(sharedSupport, "prefix")
			if !isDir(prefixPath) {
				continue
			}

			cleanRoot := filepath.Clean(rootPath)
			if _, ok := seen[cleanRoot]; ok {
				continue
			}
			seen[cleanRoot] = struct{}{}

			dxmtVer := readTrimmedFile(filepath.Join(sharedSupport, "renderer", "dxmt", "version"))
			bottles = append(bottles, Bottle{
				Name:              strings.TrimSuffix(e.Name(), ".app"),
				Launcher:          LauncherSikarugir,
				RootPath:          cleanRoot,
				PrefixPath:        filepath.Clean(prefixPath),
				DXMTVersion:       dxmtVer,
				SuggestedCacheDir: filepath.Join(sharedSupport, "dxmt-cache"),
			})
		}
	}

	return bottles, nil
}

func (s *Scanner) scanCrossOver() ([]Bottle, error) {
	var bottles []Bottle
	seen := make(map[string]struct{})

	for _, dir := range s.CrossOverDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read crossover dir %s: %w", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			rootPath := filepath.Join(dir, e.Name())
			hasDriveC := isDir(filepath.Join(rootPath, "drive_c"))
			hasConf := isFile(filepath.Join(rootPath, "cxbottle.conf"))
			if !hasDriveC && !hasConf {
				continue
			}

			cleanRoot := filepath.Clean(rootPath)
			if _, ok := seen[cleanRoot]; ok {
				continue
			}
			seen[cleanRoot] = struct{}{}

			dxmtVer := readTrimmedFile(filepath.Join(cleanRoot, "renderer", "dxmt", "version"))
			bottles = append(bottles, Bottle{
				Name:              e.Name(),
				Launcher:          LauncherCrossOver,
				RootPath:          cleanRoot,
				PrefixPath:        cleanRoot,
				DXMTVersion:       dxmtVer,
				SuggestedCacheDir: filepath.Join(cleanRoot, "dxmt-cache"),
			})
		}
	}

	return bottles, nil
}

func (s *Scanner) scanHeroic() ([]Bottle, error) {
	var bottles []Bottle
	seenPrefixes := make(map[string]struct{})

	addHeroicBottle := func(name, rootPath, prefixPath string) {
		cleanPrefix := filepath.Clean(prefixPath)
		if _, ok := seenPrefixes[cleanPrefix]; ok {
			return
		}
		seenPrefixes[cleanPrefix] = struct{}{}

		cleanRoot := filepath.Clean(rootPath)
		dxmtVer := readTrimmedFile(filepath.Join(cleanRoot, "renderer", "dxmt", "version"))
		bottles = append(bottles, Bottle{
			Name:              name,
			Launcher:          LauncherHeroic,
			RootPath:          cleanRoot,
			PrefixPath:        cleanPrefix,
			DXMTVersion:       dxmtVer,
			SuggestedCacheDir: filepath.Join(cleanRoot, "dxmt-cache"),
		})
	}

	for _, dir := range s.HeroicDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read heroic prefixes dir %s: %w", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			rootPath := filepath.Join(dir, e.Name())
			prefixPath, ok := resolveWinePrefix(rootPath)
			if !ok {
				continue
			}
			addHeroicBottle(e.Name(), rootPath, prefixPath)
		}
	}

	if s.HeroicConfig != "" {
		entries, err := os.ReadDir(s.HeroicConfig)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read heroic config dir %s: %w", s.HeroicConfig, err)
			}
		} else {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				cfgPath := filepath.Join(s.HeroicConfig, e.Name())
				winePrefix := parseHeroicWinePrefix(cfgPath)
				if winePrefix == "" {
					continue
				}
				prefixPath, ok := resolveWinePrefix(winePrefix)
				if !ok {
					continue
				}
				name := filepath.Base(filepath.Clean(winePrefix))
				if name == "" || name == "." || name == string(filepath.Separator) {
					name = strings.TrimSuffix(e.Name(), ".json")
				}
				addHeroicBottle(name, winePrefix, prefixPath)
			}
		}
	}

	return bottles, nil
}

func (s *Scanner) findBottleDXMTCaches(bottleName string) []string {
	var found []string
	for _, dir := range s.DXMTCacheDirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.EqualFold(e.Name(), bottleName) {
				continue
			}
			subDir := filepath.Join(dir, e.Name())
			subEntries, err := os.ReadDir(subDir)
			if err != nil {
				continue
			}
			for _, se := range subEntries {
				if !se.IsDir() && isShaderCacheFile(se.Name()) {
					found = append(found, filepath.Join(subDir, se.Name()))
				}
			}
		}
	}
	return found
}

func findBottleCaches(b Bottle) []string {
	var found []string

	// Scan targeted directories inside the bottle without walking large drive_c trees.
	searchRoots := []string{
		b.SuggestedCacheDir,
		b.PrefixPath,
	}
	if b.Launcher == LauncherSikarugir {
		searchRoots = append(searchRoots, filepath.Join(b.RootPath, "Contents", "SharedSupport"))
	} else {
		searchRoots = append(searchRoots, b.RootPath)
	}

	skipDirs := map[string]struct{}{
		"drive_c":    {},
		"dosdevices": {},
		"wine":       {},
		"renderer":   {},
		"Frameworks": {},
		"MacOS":      {},
		"Resources":  {},
	}

	for _, root := range searchRoots {
		if !isDir(root) {
			continue
		}
		_ = walkBounded(root, 3, skipDirs, func(path string, d fs.DirEntry) {
			if !d.IsDir() && isShaderCacheFile(d.Name()) {
				found = append(found, path)
			}
		})
	}

	// Also check standard Windows LocalAppData dxmt folders if present inside drive_c/users.
	usersDir := filepath.Join(b.PrefixPath, "drive_c", "users")
	if userEntries, err := os.ReadDir(usersDir); err == nil {
		for _, u := range userEntries {
			if !u.IsDir() || strings.HasPrefix(u.Name(), ".") {
				continue
			}
			localAppData := filepath.Join(usersDir, u.Name(), "AppData", "Local")
			if !isDir(localAppData) {
				continue
			}
			_ = walkBounded(localAppData, 2, nil, func(path string, d fs.DirEntry) {
				if !d.IsDir() && isShaderCacheFile(d.Name()) {
					found = append(found, path)
				}
			})
		}
	}

	return found
}

func walkBounded(root string, maxDepth int, skipDirs map[string]struct{}, fn func(path string, d fs.DirEntry)) error {
	cleanRoot := filepath.Clean(root)
	return filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == cleanRoot {
			return nil
		}
		rel, err := filepath.Rel(cleanRoot, path)
		if err != nil {
			return nil
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if d.IsDir() {
			if _, skip := skipDirs[d.Name()]; skip {
				return filepath.SkipDir
			}
			if depth > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if depth <= maxDepth {
			fn(path, d)
		}
		return nil
	})
}

func resolveWinePrefix(root string) (string, bool) {
	if isDir(filepath.Join(root, "drive_c")) {
		return root, true
	}
	pfx := filepath.Join(root, "pfx")
	if isDir(filepath.Join(pfx, "drive_c")) {
		return pfx, true
	}
	return "", false
}

func parseHeroicWinePrefix(cfgPath string) string {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return ""
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return ""
	}
	// Check top-level winePrefix first.
	if val, ok := raw["winePrefix"]; ok {
		var p string
		if json.Unmarshal(val, &p) == nil && p != "" {
			return p
		}
	}
	// Heroic GamesConfig files typically nest settings under the game's appName key.
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var nested struct {
			WinePrefix string `json:"winePrefix"`
		}
		if json.Unmarshal(raw[k], &nested) == nil && nested.WinePrefix != "" {
			return nested.WinePrefix
		}
	}
	return ""
}

func isShaderCacheFile(name string) bool {
	return strings.HasPrefix(name, "shaders_") && strings.HasSuffix(name, ".db")
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func readTrimmedFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func dedupeSorted(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, g := range groups {
		for _, item := range g {
			clean := filepath.Clean(item)
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
	}
	sort.Strings(out)
	return out
}
