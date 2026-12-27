package theme

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image/color"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

var uiPrefsMu sync.Mutex

const (
	TerminalName   = "terminal"
	MaxThemeBytes  = 8 << 10
	MaxThemeCount  = 64
	stateDirName   = "state"
	uiPrefsFile    = "ui.json"
	maxUIPrefBytes = 1024
)

type uiPreferences struct {
	Theme         string   `json:"theme,omitempty"`
	Fills         FillMode `json:"fills,omitempty"`
	DetailedTools bool     `json:"detailedTools,omitzero"`
}

type themeFile struct {
	Version int               `json:"version"`
	Base    string            `json:"base"`
	Surface SurfaceMode       `json:"surface,omitempty"`
	Colors  map[string]string `json:"colors"`
}

// v2RoleKeys maps the 6 canonical JSON v2 color keys to their semantic Roles.
var v2RoleKeys = map[string]Role{
	"accent":   RoleAccent,
	"running":  RoleRunning,
	"warn":     RoleWarning,
	"ok":       RoleSuccess,
	"subagent": RoleSubagent,
	"err":      RoleError,
}

// v1RoleKeys maps legacy JSON v1 color keys to Roles for backwards compatibility.
var v1RoleKeys = map[string]Role{
	"control":        RoleSecondary,
	"muted":          RoleQuiet,
	"accent":         RoleAccent,
	"link":           RoleLink,
	"success":        RoleSuccess,
	"warning":        RoleWarning,
	"error":          RoleError,
	"syntax_keyword": RoleSyntaxKeyword,
	"syntax_literal": RoleSyntaxLiteral,
	"syntax_comment": RoleSyntaxComment,
}

func ValidName(name string) bool {
	if len(name) == 0 || len(name) > 48 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '-' || c == '_')) {
			return false
		}
	}
	return true
}

func Decode(name string, source []byte) (NamedTheme, error) {
	if !utf8.Valid(source) {
		return NamedTheme{}, errors.New("expected UTF-8")
	}
	var file themeFile
	if err := json.Unmarshal(source, &file, json.RejectUnknownMembers(true)); err != nil {
		return NamedTheme{}, fmt.Errorf("invalid theme JSON: %w", err)
	}
	var base Base
	switch file.Version {
	case 1:
		if file.Base != TerminalName || file.Surface != "" {
			return NamedTheme{}, errors.New("base must be terminal and surface omitted in theme version 1")
		}
	case 2:
		base = Base(file.Base)
		if base != BaseAuto && base != BaseDark && base != BaseLight {
			if file.Base == TerminalName {
				return NamedTheme{}, errors.New("base terminal requires theme version 1")
			}
			return NamedTheme{}, errors.New("base must be auto, dark or light in theme version 2")
		}
		switch file.Surface {
		case SurfaceTransparent, SurfaceTinted, SurfaceSolid:
		default:
			return NamedTheme{}, errors.New("surface must be transparent, tinted or solid in theme version 2")
		}
	default:
		return NamedTheme{}, errors.New("expected theme version 1 or 2")
	}
	if file.Colors == nil {
		return NamedTheme{}, errors.New("colors must be a JSON object")
	}
	out := NamedTheme{Name: name, Base: base, Surface: file.Surface}
	for k, value := range file.Colors {
		var role Role
		var valid bool
		if file.Version == 2 {
			role, valid = v2RoleKeys[k]
		} else {
			role, valid = v1RoleKeys[k]
		}
		if !valid {
			return NamedTheme{}, fmt.Errorf("unknown color role %q", k)
		}
		if len(value) != 7 || value[0] != '#' {
			return NamedTheme{}, fmt.Errorf("%s must be a #RRGGBB color", k)
		}
		rgb, err := hex.DecodeString(value[1:])
		if err != nil {
			return NamedTheme{}, fmt.Errorf("%s must be a #RRGGBB color", k)
		}
		out.Colors[role] = color.NRGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 255}
	}
	return out, nil
}

// starterExample holds illustrative dark-terminal hex values for ThemeTemplate.
var starterExample = map[Role]string{
	RoleAccent:   "#8b9df5",
	RoleRunning:  "#f59e42",
	RoleWarning:  "#f9e2af",
	RoleSuccess:  "#a6e3a1",
	RoleSubagent: "#c69af7",
	RoleError:    "#f38ba8",
}

// ThemeTemplate returns an editable v2 JSON theme with all 6 semantic accents.
// Remove any key to use the default token for that role. Does not read local files.
func ThemeTemplate() string {
	file := themeFile{
		Version: 2,
		Base:    string(BaseAuto),
		Surface: SurfaceTinted,
		Colors:  make(map[string]string, len(SemanticRoles)),
	}
	for _, role := range SemanticRoles {
		if key, ok := SemanticKey(role); ok {
			file.Colors[key] = starterExample[role]
		}
	}
	body, _ := json.Marshal(file, json.Deterministic(true), jsontext.WithIndent("  "))
	return string(body) + "\n"
}

// Store reads and writes client theme preferences and ~/.hush/themes/*.json
// using rooted opens that reject symlinks and bound file sizes.
type Store struct {
	home string
}

// NewStore creates a Store rooted at home.
func NewStore(home string) Store {
	return Store{home: home}
}

// ClientStore creates a Store rooted at the current user's home directory.
func ClientStore() (Store, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return Store{}, errors.New("themes require an absolute client home directory")
	}
	return Store{home: home}, nil
}

// Home returns the Store's home directory path.
func (s Store) Home() string { return s.home }

// Book holds the discovered theme choices and any first diagnostic encountered.
type Book struct {
	Choices []NamedTheme
	Problem string
}

func openThemeDir(root *os.Root, name string) (*os.Root, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("expected a directory (not a symbolic link)")
	}
	return root.OpenRoot(name)
}

func (s Store) agent(create bool) (*os.Root, error) {
	home, err := os.OpenRoot(s.home)
	if err != nil {
		return nil, err
	}
	defer home.Close()
	if create {
		if err := home.Mkdir(".hush", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return openThemeDir(home, ".hush")
}

// Reject non-regular files, including symlinks, and bound the bytes read.
// A rooted open never resolves outside the opened directory.
func readThemeFile(root *os.Root, name string, maxBytes int) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file (not a symbolic link)")
	}
	f, err := openLocalThemeFile(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err == nil && len(raw) > maxBytes {
		err = fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return raw, err
}

func readNamedTheme(dir *os.Root, name string) (NamedTheme, error) {
	path := "~/.hush/themes/" + name + ".json"
	raw, err := readThemeFile(dir, name+".json", MaxThemeBytes)
	if err == nil {
		var out NamedTheme
		out, err = Decode(name, raw)
		if err == nil {
			return out, nil
		}
	}
	return NamedTheme{}, fmt.Errorf("%s: %w", path, err)
}

// Local files keep precedence, including validation errors for an existing
// file. Only a missing file can fall back to a preset of the same name.
func readThemeChoice(dir *os.Root, name string) (NamedTheme, error) {
	chosen, err := readNamedTheme(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		if preset, ok := Preset(name); ok {
			return preset, nil
		}
	}
	return chosen, err
}

func resolveTheme(agent *os.Root, name string) (NamedTheme, error) {
	themes, err := openThemeDir(agent, "themes")
	if errors.Is(err, fs.ErrNotExist) {
		if preset, ok := Preset(name); ok {
			return preset, nil
		}
	}
	if err != nil {
		return NamedTheme{}, fmt.Errorf("open ~/.hush/themes for %q: %w", name, err)
	}
	defer themes.Close()
	return readThemeChoice(themes, name)
}

// Load resolves override (or saved ~/.hush/state/ui.json, falling back to
// legacy ~/.hush/theme when override is empty), preferring
// ~/.hush/themes/<name>.json over built-in presets.
func (s Store) Load(override string) (NamedTheme, error) {
	fallback := NamedTheme{Name: TerminalName}
	if override != "" && !ValidName(override) {
		return fallback, errors.New("invalid --theme name: use lowercase letters, digits, hyphens and underscores")
	}
	if override == TerminalName {
		return fallback, nil
	}
	agent, err := s.agent(false)
	if errors.Is(err, fs.ErrNotExist) {
		if override == "" {
			return fallback, nil
		}
		if preset, ok := Preset(override); ok {
			return preset, nil
		}
	}
	if err != nil {
		return fallback, fmt.Errorf("open ~/.hush: %w", err)
	}
	defer agent.Close()
	name := override
	if name == "" {
		saved, err := readSavedTheme(agent)
		if err != nil {
			return fallback, err
		}
		if saved == "" || saved == TerminalName {
			return fallback, nil
		}
		name = saved
	}
	chosen, err := resolveTheme(agent, name)
	if err != nil {
		return fallback, err
	}
	return chosen, nil
}

// Launch resolves override, falling back to the saved preference on error.
func (s Store) Launch(override string) (NamedTheme, error) {
	chosen, err := s.Load(override)
	if err == nil {
		return chosen, nil
	}
	fallback := NamedTheme{Name: TerminalName}
	if override != "" {
		if saved, savedErr := s.Load(""); savedErr == nil {
			fallback = saved
		}
	}
	return fallback, err
}

// List returns terminal, built-in presets (with local overrides taking
// precedence), and up to MaxThemeCount additional JSON themes from ~/.hush/themes.
func (s Store) List(ctx context.Context) Book {
	book := Book{Choices: []NamedTheme{{Name: TerminalName}}}
	agent, err := s.agent(false)
	if errors.Is(err, fs.ErrNotExist) {
		book.Choices = append(book.Choices, Presets[:]...)
		return book
	}
	if err != nil {
		book.Problem = "Open ~/.hush: " + err.Error()
		return book
	}
	defer agent.Close()
	dir, err := openThemeDir(agent, "themes")
	if errors.Is(err, fs.ErrNotExist) {
		book.Choices = append(book.Choices, Presets[:]...)
		return book
	}
	if err != nil {
		book.Problem = "Open ~/.hush/themes: " + err.Error()
		return book
	}
	defer dir.Close()
	notice := func(msg string) {
		if book.Problem == "" {
			book.Problem = msg
		}
	}
	for _, preset := range Presets {
		chosen, err := readThemeChoice(dir, preset.Name)
		if err != nil {
			notice(err.Error())
			continue
		}
		book.Choices = append(book.Choices, chosen)
	}
	f, err := dir.Open(".")
	if err != nil {
		book.Problem = "List ~/.hush/themes: " + err.Error()
		return book
	}
	defer f.Close()
	const maxScanned = 512
	files, err := f.ReadDir(maxScanned + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		book.Problem = "List ~/.hush/themes: " + err.Error()
		return book
	}
	if len(files) > maxScanned {
		notice("Showing up to 512 entries in ~/.hush/themes")
		files = files[:maxScanned]
	}
	count := 0
	for _, file := range files {
		if ctx.Err() != nil {
			break
		}
		name, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !ValidName(name) || name == TerminalName {
			continue
		}
		if _, preset := Preset(name); preset {
			continue // resolved above
		}
		t, err := readNamedTheme(dir, name)
		if err != nil {
			notice(err.Error())
			continue
		}
		if count == MaxThemeCount {
			notice("Showing up to 64 additional themes in ~/.hush/themes")
			break
		}
		book.Choices = append(book.Choices, t)
		count++
	}
	return book
}

// Save verifies that chosen still matches disk and persists its name to
// ~/.hush/state/ui.json.
func (s Store) Save(ctx context.Context, chosen NamedTheme) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := chosen.Name
	if !ValidName(name) {
		return errors.New("invalid theme name")
	}
	agent, err := s.agent(true)
	if err != nil {
		return err
	}
	defer agent.Close()
	if name != TerminalName {
		onDisk, err := resolveTheme(agent, name)
		if err != nil {
			return err
		}
		if onDisk != chosen {
			return errors.New("theme changed on disk; reopen Themes to preview the edited file")
		}
	}
	return writeUIPreferences(ctx, agent, func(p *uiPreferences) {
		p.Theme = name
	}, true, false)
}

// LoadFills reads ~/.hush/state/ui.json (falling back to legacy ~/.hush/fills),
// returning FillAuto when absent.
func (s Store) LoadFills() (FillMode, error) {
	agent, err := s.agent(false)
	if errors.Is(err, fs.ErrNotExist) {
		return FillAuto, nil
	}
	if err != nil {
		return FillAuto, fmt.Errorf("open ~/.hush: %w", err)
	}
	defer agent.Close()
	return readSavedFills(agent)
}

// SaveFills persists mode to ~/.hush/state/ui.json atomically.
func (s Store) SaveFills(ctx context.Context, mode FillMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if mode != FillAuto && mode != FillOn && mode != FillOff {
		return errors.New("invalid fill mode")
	}
	agent, err := s.agent(true)
	if err != nil {
		return err
	}
	defer agent.Close()
	return writeUIPreferences(ctx, agent, func(p *uiPreferences) {
		p.Fills = mode
	}, false, true)
}

// LoadDetailedTools reads ~/.hush/state/ui.json and returns whether tool
// details should render expanded by default.
func (s Store) LoadDetailedTools() (bool, error) {
	agent, err := s.agent(false)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open ~/.hush: %w", err)
	}
	defer agent.Close()
	prefs, ok, err := readUIPreferences(agent)
	if err != nil || !ok {
		return false, err
	}
	return prefs.DetailedTools, nil
}

// SaveDetailedTools persists the detailed tool output preference to
// ~/.hush/state/ui.json atomically.
func (s Store) SaveDetailedTools(ctx context.Context, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	agent, err := s.agent(true)
	if err != nil {
		return err
	}
	defer agent.Close()
	return writeUIPreferences(ctx, agent, func(p *uiPreferences) {
		p.DetailedTools = enabled
	}, false, false)
}

func openStateDir(agent *os.Root, create bool) (*os.Root, error) {
	if create {
		if err := agent.Mkdir(stateDirName, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return openThemeDir(agent, stateDirName)
}

func readUIPreferences(agent *os.Root) (uiPreferences, bool, error) {
	stateDir, err := openStateDir(agent, false)
	if errors.Is(err, fs.ErrNotExist) {
		return uiPreferences{}, false, nil
	}
	if err != nil {
		return uiPreferences{}, false, fmt.Errorf("open ~/.hush/%s: %w", stateDirName, err)
	}
	defer stateDir.Close()
	raw, err := readThemeFile(stateDir, uiPrefsFile, maxUIPrefBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return uiPreferences{}, false, nil
	}
	if err != nil {
		return uiPreferences{}, false, fmt.Errorf("read ~/.hush/%s/%s: %w", stateDirName, uiPrefsFile, err)
	}
	if !utf8.Valid(raw) {
		return uiPreferences{}, false, fmt.Errorf("~/.hush/%s/%s: expected UTF-8", stateDirName, uiPrefsFile)
	}
	var prefs uiPreferences
	if err := json.Unmarshal(raw, &prefs, json.RejectUnknownMembers(true)); err != nil {
		return uiPreferences{}, false, fmt.Errorf("~/.hush/%s/%s: invalid JSON: %w", stateDirName, uiPrefsFile, err)
	}
	return prefs, true, nil
}

func readSavedTheme(agent *os.Root) (string, error) {
	prefs, ok, err := readUIPreferences(agent)
	if err != nil {
		return "", err
	}
	if ok && prefs.Theme != "" {
		if prefs.Theme == TerminalName || ValidName(prefs.Theme) {
			return prefs.Theme, nil
		}
		return "", fmt.Errorf("~/.hush/%s/%s: expected one valid theme name", stateDirName, uiPrefsFile)
	}
	current, err := readThemeFile(agent, "theme", 128)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read ~/.hush/theme: %w", err)
	}
	name := strings.TrimSpace(string(current))
	if name == TerminalName || ValidName(name) {
		return name, nil
	}
	return "", errors.New("~/.hush/theme: expected one valid theme name")
}

func readSavedFillsWithPresence(agent *os.Root) (FillMode, bool, error) {
	prefs, ok, err := readUIPreferences(agent)
	if err != nil {
		return FillAuto, false, err
	}
	if ok && prefs.Fills != "" {
		switch prefs.Fills {
		case FillAuto, FillOn, FillOff:
			return prefs.Fills, true, nil
		}
		return FillAuto, false, fmt.Errorf("~/.hush/%s/%s: expected fills auto, on or off", stateDirName, uiPrefsFile)
	}
	raw, err := readThemeFile(agent, "fills", 16)
	if errors.Is(err, fs.ErrNotExist) {
		return FillAuto, false, nil
	}
	if err != nil {
		return FillAuto, false, fmt.Errorf("read ~/.hush/fills: %w", err)
	}
	switch mode := FillMode(strings.TrimSpace(string(raw))); mode {
	case FillAuto, FillOn, FillOff:
		return mode, true, nil
	}
	return FillAuto, false, errors.New("~/.hush/fills: expected auto, on or off")
}

func readSavedFills(agent *os.Root) (FillMode, error) {
	mode, _, err := readSavedFillsWithPresence(agent)
	return mode, err
}

func removeLegacyRegular(agent *os.Root, name string) {
	info, err := agent.Lstat(name)
	if err == nil && info.Mode().IsRegular() {
		_ = agent.Remove(name)
	}
}

func writeUIPreferences(ctx context.Context, agent *os.Root, update func(*uiPreferences), setTheme, setFills bool) error {
	uiPrefsMu.Lock()
	defer uiPrefsMu.Unlock()
	var prefs uiPreferences
	if existing, ok, err := readUIPreferences(agent); err == nil && ok {
		prefs.DetailedTools = existing.DetailedTools
	}
	migratedTheme := setTheme
	migratedFills := setFills
	if !setTheme {
		if saved, err := readSavedTheme(agent); err == nil {
			prefs.Theme = saved
			migratedTheme = true
		}
	}
	if !setFills {
		if saved, present, err := readSavedFillsWithPresence(agent); err == nil {
			if present {
				prefs.Fills = saved
			}
			migratedFills = true
		}
	}
	update(&prefs)
	encoded, err := json.Marshal(prefs, json.Deterministic(true))
	if err != nil {
		return err
	}
	stateDir, err := openStateDir(agent, true)
	if err != nil {
		return err
	}
	defer stateDir.Close()
	if err := writePreference(ctx, stateDir, uiPrefsFile, string(encoded)); err != nil {
		return err
	}
	if migratedTheme {
		removeLegacyRegular(agent, "theme")
	}
	if migratedFills {
		removeLegacyRegular(agent, "fills")
	}
	return nil
}

// Replace, rather than follow or truncate, a one-line preference file.
func writePreference(ctx context.Context, agent *os.Root, file, value string) error {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := "." + file + "-" + hex.EncodeToString(nonce[:])
	f, err := agent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer agent.Remove(tmp)
	_, writeErr := io.WriteString(f, value+"\n")
	if err := errors.Join(writeErr, f.Close(), ctx.Err()); err != nil {
		return err
	}
	return agent.Rename(tmp, file)
}

// ResolveNamed loads a theme by name (override or saved ~/.hush/state/ui.json),
// preferring ~/.hush/themes/<name>.json over built-in presets, falling back to terminal.
func ResolveNamed(override string) NamedTheme {
	name := strings.TrimSpace(override)
	if name == TerminalName {
		return NamedTheme{Name: TerminalName}
	}
	store, err := ClientStore()
	if err != nil {
		if preset, ok := Preset(name); ok {
			return preset
		}
		return NamedTheme{Name: TerminalName}
	}
	chosen, _ := store.Launch(name)
	return chosen
}

// ResolveSavedFills reads ~/.hush/state/ui.json (or legacy ~/.hush/fills)
// unless an explicit override is given.
func ResolveSavedFills(override FillMode) FillMode {
	switch override {
	case FillOn, FillOff, FillAuto:
		return override
	}
	store, err := ClientStore()
	if err != nil {
		return FillAuto
	}
	mode, err := store.LoadFills()
	if err != nil {
		return FillAuto
	}
	return mode
}

// SaveSelection persists the selected theme name and fill mode to
// ~/.hush/state/ui.json atomically using rooted opens.
func SaveSelection(themeName string, fills FillMode) error {
	store, err := ClientStore()
	if err != nil {
		return err
	}
	if themeName == "" {
		themeName = TerminalName
	}
	if themeName != TerminalName && !ValidName(themeName) {
		return fmt.Errorf("invalid theme name %q", themeName)
	}
	if fills != FillOff && fills != FillOn {
		fills = FillAuto
	}
	agent, err := store.agent(true)
	if err != nil {
		return err
	}
	defer agent.Close()
	return writeUIPreferences(context.Background(), agent, func(p *uiPreferences) {
		p.Theme = themeName
		p.Fills = fills
	}, true, true)
}

// SaveSelectionIn persists theme and fills under dir/state/ui.json (testable seam).
func SaveSelectionIn(dir, themeName string, fills FillMode) error {
	if themeName == "" {
		themeName = TerminalName
	}
	if themeName != TerminalName && !ValidName(themeName) {
		return fmt.Errorf("invalid theme name %q", themeName)
	}
	if fills != FillOff && fills != FillOn {
		fills = FillAuto
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeUIPreferences(context.Background(), root, func(p *uiPreferences) {
		p.Theme = themeName
		p.Fills = fills
	}, true, true)
}

// ResolveSavedDetailedTools reads ~/.hush/state/ui.json and returns whether
// detailed tool output mode is saved as enabled.
func ResolveSavedDetailedTools() bool {
	store, err := ClientStore()
	if err != nil {
		return false
	}
	enabled, err := store.LoadDetailedTools()
	if err != nil {
		return false
	}
	return enabled
}

// SaveDetailedTools persists the detailed tool output preference to
// ~/.hush/state/ui.json atomically using rooted opens.
func SaveDetailedTools(enabled bool) error {
	store, err := ClientStore()
	if err != nil {
		return err
	}
	return store.SaveDetailedTools(context.Background(), enabled)
}

// SaveDetailedToolsIn persists detailed tool output mode under dir/state/ui.json (testable seam).
func SaveDetailedToolsIn(dir string, enabled bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeUIPreferences(context.Background(), root, func(p *uiPreferences) {
		p.DetailedTools = enabled
	}, false, false)
}
