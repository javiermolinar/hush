package v2

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type fileBrowseBackend interface {
	WorkspaceFileScope(context.Context, sdk.WorkspaceFileTarget) (sdk.WorkspaceFileScope, error)
	ListWorkspaceFiles(context.Context, sdk.WorkspaceFileTarget, string, string, int, string) (sdk.WorkspaceFilePage, error)
}

type fileSearchBackend interface {
	SearchWorkspaceFiles(context.Context, sdk.WorkspaceFileTarget, string, int) (sdk.WorkspaceFileSearchResult, error)
}

type fileScopeWatchBackend interface {
	WatchWorkspaceFileScope(context.Context, sdk.WorkspaceFileTarget) <-chan sdk.WorkspaceFileScopeUpdate
}

// Keep the SDK client's workspace-file methods checked at compile time since
// tui/v2 detects them through optional interfaces.
var _ interface {
	fileBrowseBackend
	fileSearchBackend
	fileScopeWatchBackend
} = (*sdk.Client)(nil)

const (
	fileSearchDelay       = 150 * time.Millisecond
	fileScopeTimeout      = 5 * time.Second
	fileScopePollInterval = 5 * time.Second
	browsePathsActionID   = "browse-paths"
	workspaceRootChoice   = "root:workspace"
	homeRootChoice        = "root:home"
)

var browsePathsPaletteAction = paletteAction{
	id:    browsePathsActionID,
	slash: "Browse paths…",
	title: "Browse granted locations",
}

type fileTokenKind uint8

const (
	fileMention fileTokenKind = iota
	fileHome
	fileAbsolute
	fileRoots
)

type fileChoice struct {
	Path      string
	Directory bool
}

type fileToken struct {
	start, end       int
	dir, query, base string // dir is the listing prefix; base restores an absolute workspace path
	kind             fileTokenKind
}

type filePicker struct {
	owner                   sdk.ID
	prefix, query, base     string
	kind                    fileTokenKind
	start                   int
	sourceText              string
	records                 []fileChoice
	waiting, failed, hidden bool
	partial                 bool
	selected                int
	generation              uint64
	rev                     uint64
}

func (p *filePicker) reset() {
	rev := p.rev + 1
	*p = filePicker{rev: rev}
}

func (p *filePicker) matches(v fileToken, query string) bool {
	return p.start == v.start && p.prefix == v.dir && p.query == query && p.kind == v.kind && p.base == v.base
}

type fileScopeLease struct {
	owner      sdk.ID
	target     sdk.WorkspaceFileTarget
	generation uint64
	scope      sdk.WorkspaceFileScope
	pushed     bool
	revision   string
	ctx        context.Context
	cancel     context.CancelFunc
}

type fileScopeMsg struct {
	generation uint64
	scope      sdk.WorkspaceFileScope
}

type fileScopeWatchMsg struct {
	generation uint64
	source     <-chan sdk.WorkspaceFileScopeUpdate
	update     sdk.WorkspaceFileScopeUpdate
	ok         bool
}

type renewFileScopeMsg uint64

type nativeFilePageMsg struct {
	generation uint64
	files      []fileChoice
	cursor     string
	nextCursor string
	pages      int
	err        error
}

type nativeFileSearchMsg struct {
	generation uint64
	result     sdk.WorkspaceFileSearchResult
	err        error
}

func byteBoundary(s string, i int) bool {
	return i >= 0 && i <= len(s) && (i == len(s) || utf8.RuneStart(s[i]))
}

func hasControlChars(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

func validFileRef(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.HasPrefix(p, "../") && !strings.HasPrefix(p, "/") && p == path.Clean(p) &&
		!hasControlChars(p) && !strings.ContainsAny(p, "\\\"@:") && len(p) <= 2048
}

func validWorkspaceDirectory(cwd string) bool {
	// POSIX paths on the backend host, not client filesystem paths.
	return path.IsAbs(cwd) && utf8.ValidString(cwd) && utf8.RuneCountInString(cwd) <= 4096 && !strings.ContainsRune(cwd, 0)
}

func fuzzyMatchPath(value, query string) bool {
	if query == "" {
		return true
	}
	value = strings.ToLower(value)
	query = strings.ToLower(strings.TrimSpace(query))
	for _, r := range query {
		i := strings.IndexRune(value, r)
		if i < 0 {
			return false
		}
		value = value[i+len(string(r)):]
	}
	return true
}

func fileTokenAt(s string, at int) (fileToken, bool) {
	if !byteBoundary(s, at) {
		return fileToken{}, false
	}
	before := s[:at]
	line := strings.LastIndexByte(before, '\n') + 1
	start, end, tail := 0, len(s), ""
	quoted := false
	if i := strings.LastIndexByte(before[line:], '"'); i >= 0 {
		quote := line + i
		start = quote
		if quote > line && before[quote-1] == '@' {
			start--
		}
		prev, _ := utf8.DecodeLastRuneInString(before[:start])
		tail = before[quote+1:]
		quoted = (start == 0 || unicode.IsSpace(prev)) &&
			(start < quote || strings.HasPrefix(tail, "/") || strings.HasPrefix(tail, "~"))
	}
	if quoted {
		suffix := s[at:]
		if i := strings.IndexAny(suffix, "\"\n"); i >= 0 {
			end = at + i
			if suffix[i] == '"' {
				end++
			}
		}
	} else {
		start = strings.LastIndexFunc(before, unicode.IsSpace) + 1
		// The index is the delimiter's first byte.
		for start < at && !byteBoundary(s, start) {
			start++
		}
		if start >= at {
			return fileToken{}, false
		}
		tail = before[start:]
	}
	kind := fileMention
	switch {
	case s[start] == '@':
		if !quoted {
			tail = tail[1:]
		}
		if strings.HasPrefix(tail, "/") {
			return fileToken{}, false
		}
	case tail == "~" || strings.HasPrefix(tail, "~/"):
		kind = fileHome
		if tail == "~" {
			tail = "~/"
		}
	case strings.HasPrefix(tail, "/"):
		kind = fileAbsolute
	default:
		return fileToken{}, false
	}
	if strings.ContainsAny(tail, "\\\"@:") || hasControlChars(tail) {
		return fileToken{}, false
	}
	if !quoted {
		if i := strings.IndexFunc(s[at:], unicode.IsSpace); i >= 0 {
			end = at + i
		}
	}
	dir, query := "", tail
	if i := strings.LastIndexByte(tail, '/'); i >= 0 {
		dir, query = tail[:i+1], tail[i+1:]
	}
	// Absolute tokens are checked after removing the known workspace prefix.
	if kind != fileAbsolute && dir != "" && !validFileRef(strings.TrimSuffix(dir, "/")) {
		return fileToken{}, false
	}
	return fileToken{start: start, end: end, dir: dir, query: query, kind: kind}, true
}

// Model-side capability, scope lease, and backend RPC management.

func (m *Model) nativeFiles() bool {
	if _, ok := m.backend.(fileBrowseBackend); !ok {
		return false
	}
	v := m.store.Capabilities["workspaceFiles"]
	return v == sdk.WorkspaceFilesVersion || v == sdk.WorkspaceFileSearchVersion || v == sdk.WorkspaceFileProjectPathsVersion
}

func (m *Model) nativeFileSearch() bool {
	if !m.nativeFiles() {
		return false
	}
	if _, ok := m.backend.(fileSearchBackend); !ok {
		return false
	}
	v := m.store.Capabilities["workspaceFiles"]
	return v == sdk.WorkspaceFileSearchVersion || v == sdk.WorkspaceFileProjectPathsVersion
}

func (m *Model) fileScopePushSupported() bool {
	if m.fileScopePushDisabled {
		return false
	}
	if _, ok := m.backend.(fileScopeWatchBackend); !ok {
		return false
	}
	return m.store.Capabilities["workspaceScopeWatch"] == sdk.WorkspaceScopeWatchVersion
}

// fileTarget selects what authorizes the picker: the active thread or, before
// the first message, a prospective thread in the local focused workspace.
// Typing never creates a thread to browse files.
func (m *Model) fileTarget() (sdk.WorkspaceFileTarget, bool) {
	if m.store.ActiveThreadID.Valid() {
		return sdk.WorkspaceFileTarget{ThreadID: m.store.ActiveThreadID}, m.store.Connected
	}
	cwd := m.store.FocusedWorkspaceCWD()
	return sdk.WorkspaceFileTarget{CWD: cwd}, m.nativeFileSearch() && m.opts.WorkspaceLocal && filepath.IsAbs(cwd)
}

func (m *Model) stopFileRequest() {
	if m.fileReqCancel != nil {
		m.fileReqCancel()
		m.fileReqCancel = nil
	}
	m.fileReqGen = 0
	m.fileReqTarget = sdk.WorkspaceFileTarget{}
	if m.threadView.files.waiting {
		m.threadView.files.waiting = false
		m.threadView.files.rev++
	}
}

func (m *Model) stopFileScope() {
	if m.fileScope.cancel != nil {
		m.fileScope.cancel()
	}
	m.fileScope = fileScopeLease{}
	m.stopFileRequest()
	m.threadView.files.reset()
	m.syncFileContext()
}

func (m *Model) currentFileScope() sdk.WorkspaceFileScope {
	target, ok := m.fileTarget()
	if ok && m.fileScope.owner == m.store.ActiveThreadID && m.fileScope.target == target {
		return m.fileScope.scope
	}
	return sdk.WorkspaceFileScope{}
}

func (m *Model) activeWorkspaceBrowsePath() string {
	if !m.currentFileScope().Workspace {
		return ""
	}
	cwd := m.fileScope.target.CWD
	if m.store.ActiveThreadID.Valid() {
		cwd = ""
		if m.store.ActiveState != nil && m.store.ActiveState.Agent.CWD != "" {
			cwd = m.store.ActiveState.Agent.CWD
		} else if info := m.store.Threads[m.store.ActiveThreadID]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" {
			cwd = info.Checkout.CWD
		}
	}
	if cwd == "/" || !validWorkspaceDirectory(cwd) || path.Clean(cwd) != cwd || strings.ContainsAny(cwd, "\\\"@:") || hasControlChars(cwd) {
		return ""
	}
	return cwd + "/"
}

func (m *Model) syncFileContext() {
	scope := m.currentFileScope()
	wsPath := m.activeWorkspaceBrowsePath()
	search := m.nativeFileSearch()
	owner := m.store.ActiveThreadID
	tv := &m.threadView
	if tv.fileScope != scope || tv.fileWorkspacePath != wsPath || tv.fileSearchEnabled != search || tv.fileOwner != owner {
		tv.fileScope = scope
		tv.fileWorkspacePath = wsPath
		tv.fileSearchEnabled = search
		tv.fileOwner = owner
		tv.files.rev++
	}
}

func (m *Model) syncFileScope() tea.Cmd {
	target, ok := m.fileTarget()
	if !m.nativeFiles() || !ok {
		if m.fileScope.generation != 0 {
			m.stopFileScope()
		} else {
			m.syncFileContext()
		}
		return nil
	}
	watcher, hasWatch := m.backend.(fileScopeWatchBackend)
	pushed := m.fileScopePushSupported() && hasWatch
	if s := m.fileScope; s.owner == m.store.ActiveThreadID && s.target == target && s.pushed == pushed && s.generation != 0 {
		m.syncFileContext()
		return nil
	}
	m.stopFileScope()
	ctx, cancel := context.WithCancel(m.ctx)
	s := fileScopeLease{
		owner:      m.store.ActiveThreadID,
		target:     target,
		generation: m.allocToken(),
		pushed:     pushed,
		ctx:        ctx,
		cancel:     cancel,
	}
	m.fileScope = s
	m.syncFileContext()
	if !pushed {
		return m.fileScopeCommand()
	}
	return func() tea.Msg {
		if ctx.Err() != nil {
			return nil
		}
		return awaitFileScopeWatch(s, watcher.WatchWorkspaceFileScope(ctx, target))()
	}
}

func awaitFileScopeWatch(s fileScopeLease, source <-chan sdk.WorkspaceFileScopeUpdate) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-s.ctx.Done():
			return nil
		case v, ok := <-source:
			return fileScopeWatchMsg{generation: s.generation, source: source, update: v, ok: ok}
		}
	}
}

func (m *Model) receiveFileScopeWatch(msg fileScopeWatchMsg) tea.Cmd {
	s := m.fileScope
	if !s.pushed || msg.generation != s.generation || s.owner != m.store.ActiveThreadID {
		return nil
	}
	if sdk.IsCode(msg.update.Err, "unsupported_capability") {
		m.fileScopePushDisabled = true
		return m.syncFileScope()
	}
	if !msg.ok {
		return nil
	}
	return tea.Batch(m.applyFileScope(msg.update.Scope, msg.update.Revision), awaitFileScopeWatch(s, msg.source))
}

func (m *Model) fileScopeCommand() tea.Cmd {
	backend, ok := m.backend.(fileBrowseBackend)
	if !ok {
		return nil
	}
	s := m.fileScope
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(s.ctx, fileScopeTimeout)
		defer cancel()
		scope, err := backend.WorkspaceFileScope(ctx, s.target)
		if err != nil {
			scope = sdk.WorkspaceFileScope{}
		}
		if s.ctx.Err() != nil {
			return nil
		}
		return fileScopeMsg{generation: s.generation, scope: scope}
	}
}

func (m *Model) receiveFileScope(v fileScopeMsg) tea.Cmd {
	s := &m.fileScope
	if s.pushed || v.generation != s.generation || s.owner != m.store.ActiveThreadID {
		return nil
	}
	return tea.Batch(
		m.applyFileScope(v.scope, ""),
		tea.Tick(fileScopePollInterval, func(time.Time) tea.Msg { return renewFileScopeMsg(v.generation) }),
	)
}

func (m *Model) receiveRenewFileScope(gen renewFileScopeMsg) tea.Cmd {
	s := m.fileScope
	if s.pushed || uint64(gen) != s.generation || s.owner != m.store.ActiveThreadID {
		return nil
	}
	return m.fileScopeCommand()
}

func (m *Model) applyFileScope(scope sdk.WorkspaceFileScope, revision string) tea.Cmd {
	s := &m.fileScope
	if s.scope != scope || s.revision != revision {
		m.stopFileRequest()
		m.threadView.files.reset()
	}
	s.scope, s.revision = scope, revision
	m.syncFileContext()
	return m.syncFilePicker()
}

func (m *Model) syncFilePicker() tea.Cmd {
	m.syncFileContext()
	tv := &m.threadView
	text := tv.composer.Value()
	var v fileToken
	var ok bool
	if !m.overlay.Active() && !m.showHelp && m.mainMode == MainThread && m.focus == FocusComposer &&
		tv.fileAvailable("") && strings.ContainsAny(text, "@~/") {
		v, ok = tv.currentFileToken()
	}
	p := &tv.files
	if !ok {
		m.stopFileRequest()
		if p.kind != fileMention && p.sourceText != text {
			p.reset()
		}
		return nil
	}
	if p.sourceText != text {
		p.hidden = false
		p.sourceText = text
		p.selected = 0
		p.rev++
	}
	if p.hidden {
		m.stopFileRequest()
		return nil
	}
	query := tv.fileSearchQuery(v)
	if p.generation != 0 && p.owner == m.store.ActiveThreadID && p.matches(v, query) {
		return nil
	}
	m.stopFileRequest()
	gen := m.allocToken()
	rev := p.rev + 1
	*p = filePicker{
		owner:      m.store.ActiveThreadID,
		start:      v.start,
		prefix:     v.dir,
		query:      query,
		kind:       v.kind,
		base:       v.base,
		sourceText: text,
		generation: gen,
		rev:        rev,
	}
	if v.kind == fileRoots {
		scope := m.currentFileScope()
		if scope.Workspace {
			p.records = append(p.records, fileChoice{Path: workspaceRootChoice, Directory: true})
		}
		if scope.Home {
			p.records = append(p.records, fileChoice{Path: homeRootChoice, Directory: true})
		}
		return nil
	}
	if m.fileScope.ctx == nil {
		return nil
	}
	p.waiting = true
	reqCtx, cancel := context.WithCancel(m.fileScope.ctx)
	m.fileReqCancel = cancel
	m.fileReqGen = gen
	m.fileReqTarget = m.fileScope.target
	if query != "" {
		return m.searchNativeFilesCmd(reqCtx, gen, m.fileScope.target, query)
	}
	scope := m.currentFileScope()
	if v.kind == fileMention && v.dir == "" && scope.Home {
		p.records = []fileChoice{{Path: "~", Directory: true}}
		if !scope.Workspace {
			m.stopFileRequest()
			return nil
		}
	}
	return m.nativeFilePageCmd(reqCtx, gen, m.fileScope.target, v.dir, "", 4)
}

func browseNativeFiles(ctx context.Context, backend fileBrowseBackend, target sdk.WorkspaceFileTarget, prefix, cursor string, limit int) ([]fileChoice, string, error) {
	ctx, cancel := context.WithTimeout(ctx, fileScopeTimeout)
	defer cancel()
	root, directory := "workspace", strings.TrimSuffix(prefix, "/")
	if strings.HasPrefix(prefix, "~/") {
		root, directory = "home", strings.TrimSuffix(strings.TrimPrefix(prefix, "~/"), "/")
	}
	page, err := backend.ListWorkspaceFiles(ctx, target, root, directory, limit, cursor)
	if err != nil {
		return nil, "", err
	}
	files := make([]fileChoice, 0, len(page.Entries))
	for _, f := range page.Entries {
		if prefix == "" && f.Name == "~" {
			continue // reserved home selector
		}
		files = append(files, fileChoice{Path: prefix + f.Name, Directory: f.Directory})
	}
	return files, page.NextCursor, nil
}

func (m *Model) nativeFilePageCmd(reqCtx context.Context, gen uint64, target sdk.WorkspaceFileTarget, prefix, cursor string, pages int) tea.Cmd {
	backend, ok := m.backend.(fileBrowseBackend)
	if !ok {
		m.stopFileRequest()
		return nil
	}
	return func() tea.Msg {
		files, nextCursor, err := browseNativeFiles(reqCtx, backend, target, prefix, cursor, 100)
		if reqCtx.Err() != nil {
			return nil
		}
		return nativeFilePageMsg{
			generation: gen,
			files:      files,
			cursor:     cursor,
			nextCursor: nextCursor,
			pages:      pages,
			err:        err,
		}
	}
}

func (m *Model) receiveNativeFilePage(v nativeFilePageMsg) tea.Cmd {
	p := &m.threadView.files
	if m.fileReqCancel == nil || v.generation != m.fileReqGen || v.generation != p.generation ||
		p.owner != m.store.ActiveThreadID || !m.threadView.fileAvailable(p.prefix) {
		return nil
	}
	p.waiting, p.failed = false, v.err != nil
	p.rev++
	if p.failed {
		p.records = nil
		m.stopFileRequest()
		return nil
	}
	seen := make(map[string]bool, len(p.records))
	for _, known := range p.records {
		seen[known.Path] = true
	}
	for _, item := range v.files {
		item.Path = strings.TrimSuffix(item.Path, "/")
		if validFileRef(item.Path) && !seen[item.Path] && strings.HasPrefix(item.Path, p.prefix) && !strings.Contains(strings.TrimPrefix(item.Path, p.prefix), "/") {
			p.records = append(p.records, item)
			seen[item.Path] = true
		}
	}
	if v.pages > 1 && v.nextCursor != "" && v.nextCursor != v.cursor && m.fileScope.ctx != nil {
		p.waiting = true
		reqCtx, cancel := context.WithCancel(m.fileScope.ctx)
		if m.fileReqCancel != nil {
			m.fileReqCancel()
		}
		m.fileReqCancel = cancel
		return m.nativeFilePageCmd(reqCtx, p.generation, m.fileReqTarget, p.prefix, v.nextCursor, v.pages-1)
	}
	m.stopFileRequest()
	return nil
}

func (m *Model) searchNativeFilesCmd(reqCtx context.Context, gen uint64, target sdk.WorkspaceFileTarget, query string) tea.Cmd {
	backend, ok := m.backend.(fileSearchBackend)
	if !ok {
		m.stopFileRequest()
		return nil
	}
	return func() tea.Msg {
		timer := time.NewTimer(fileSearchDelay)
		defer timer.Stop()
		select {
		case <-reqCtx.Done():
			return nil
		case <-timer.C:
		}
		if reqCtx.Err() != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(reqCtx, fileScopeTimeout)
		defer cancel()
		result, err := backend.SearchWorkspaceFiles(ctx, target, query, sdk.WorkspaceFileSearchLimit)
		if reqCtx.Err() != nil {
			return nil
		}
		return nativeFileSearchMsg{generation: gen, result: result, err: err}
	}
}

func (m *Model) receiveNativeFileSearch(v nativeFileSearchMsg) {
	p := &m.threadView.files
	if m.fileReqCancel == nil || v.generation != m.fileReqGen || v.generation != p.generation ||
		p.owner != m.store.ActiveThreadID || p.query == "" || !m.currentFileScope().Workspace {
		return
	}
	m.stopFileRequest()
	p.waiting, p.failed = false, v.err != nil
	p.rev++
	if p.failed {
		return
	}
	p.partial = v.result.Partial
	for _, hit := range v.result.Matches {
		if validFileRef(hit.Path) && hit.Path != "~" && !strings.HasPrefix(hit.Path, "~/") {
			p.records = append(p.records, fileChoice{Path: hit.Path, Directory: hit.Directory})
			if len(p.records) >= sdk.WorkspaceFileSearchLimit {
				break
			}
		}
	}
}

// ThreadViewModel-side token resolution, completion editing, and docked popup rendering.

func (tv *ThreadViewModel) fileAvailable(dir string) bool {
	if strings.HasPrefix(dir, "~/") {
		return tv.fileScope.Home
	}
	return tv.fileScope.Workspace || (dir == "" && tv.fileScope.Home)
}

func (tv *ThreadViewModel) pathRootsAvailable() bool {
	return tv.fileScope.Workspace || tv.fileScope.Home
}

func (tv *ThreadViewModel) workspaceBrowsePath() string {
	if !tv.fileScope.Workspace {
		return ""
	}
	return tv.fileWorkspacePath
}

func (tv *ThreadViewModel) rootChoicePath(choice string) string {
	if choice == homeRootChoice {
		return "~/"
	}
	if base := tv.workspaceBrowsePath(); base != "" {
		return base
	}
	return "@"
}

func (tv *ThreadViewModel) fileSearchQuery(v fileToken) string {
	if v.kind != fileMention || v.dir != "" || !tv.fileSearchEnabled || !tv.fileScope.Workspace {
		return ""
	}
	q := strings.TrimSpace(v.query)
	if q == "~" || len(q) > sdk.WorkspaceFileSearchQueryBytes {
		return ""
	}
	return q
}

func (tv *ThreadViewModel) currentFileToken() (fileToken, bool) {
	val := tv.composer.Value()
	v, ok := fileTokenAt(val, tv.composer.caret(val))
	if !ok || tv.composer.draft().overlapsPaste(v.start, v.end) || v.kind != fileMention && !tv.pathRootsAvailable() {
		return fileToken{}, false
	}
	if v.kind == fileAbsolute {
		if v.dir == "/" && v.query == "" {
			// A leading unquoted slash opens commands unless the user chose
			// Browse paths…. Never interpret it as a filesystem root.
			p := &tv.files
			if v.start == 0 && val[0] == '/' &&
				(p.kind != fileRoots || p.sourceText != val || p.owner != tv.fileOwner) {
				return fileToken{}, false
			}
			v.kind, v.dir = fileRoots, ""
			return v, true
		}
		base := tv.workspaceBrowsePath()
		dir, inside := strings.CutPrefix(v.dir, base)
		if base == "" || !inside || strings.HasPrefix(dir, "~/") || dir != "" && !validFileRef(strings.TrimSuffix(dir, "/")) {
			return fileToken{}, false
		}
		v.base, v.dir = base, dir
	}
	return v, tv.fileAvailable(v.dir)
}

func (tv *ThreadViewModel) openPathRoots() {
	if !tv.composerFocused || tv.slashDismissed || tv.archiveDock || tv.composer.Value() != "/" || !tv.composer.atEnd() || !tv.pathRootsAvailable() {
		return
	}
	tv.slashDismissed = true
	tv.slashCursor = 0
	rev := tv.files.rev + 1
	tv.files = filePicker{
		owner:      tv.fileOwner,
		kind:       fileRoots,
		sourceText: "/",
		rev:        rev,
	}
}

func (tv *ThreadViewModel) fileSuggestions() (fileToken, []fileChoice, bool) {
	if !tv.composerFocused || tv.archiveDock || tv.files.generation == 0 || tv.files.hidden || tv.files.owner != tv.fileOwner {
		return fileToken{}, nil, false
	}
	v, ok := tv.currentFileToken()
	if !ok || !tv.files.matches(v, tv.fileSearchQuery(v)) {
		return fileToken{}, nil, false
	}
	if v.kind == fileRoots {
		return v, tv.files.records, true
	}
	if tv.files.query != "" {
		return v, tv.files.records, true
	}
	choices := make([]fileChoice, 0, len(tv.files.records))
	for _, item := range tv.files.records {
		if !strings.HasPrefix(item.Path, v.dir) {
			continue
		}
		if !fuzzyMatchPath(strings.TrimPrefix(item.Path, v.dir), v.query) {
			continue
		}
		choices = append(choices, item)
	}
	return v, choices, true
}

func (tv *ThreadViewModel) replaceFile(target string) bool {
	v, choices, ok := tv.fileSuggestions()
	if !ok {
		return false
	}
	selected := tv.files.selected
	if target != "" {
		selected = slices.IndexFunc(choices, func(f fileChoice) bool { return f.Path == target })
	}
	if selected < 0 || selected >= len(choices) {
		return false
	}
	f := choices[selected]
	value := v.base + f.Path
	if f.Directory {
		value += "/"
	}
	if v.kind == fileRoots {
		value = tv.rootChoicePath(f.Path)
	}
	quoted := strings.IndexFunc(value, unicode.IsSpace) >= 0
	if quoted {
		value = `"` + value + `"`
	}
	if v.kind == fileMention {
		value = "@" + value
	}
	cursor := len(value)
	if f.Directory && quoted {
		cursor-- // stay inside quotes to keep completing into the directory
	} else if !f.Directory && v.end == len(tv.composer.Value()) {
		value += " "
		cursor++
	}
	if !tv.composer.replaceAt(v.start, v.end, value, cursor) {
		return false
	}
	tv.historyIdx = -1
	tv.historyScratch = composerDraft{}
	tv.resizeInternal()
	if !f.Directory {
		// Hide the picker after completing a file so an immediate Enter submits
		// even when the caret sits before preserved suffix text.
		tv.files.hidden = true
		tv.files.sourceText = tv.composer.Value()
		tv.files.rev++
	}
	return true
}

func renderPopupRule(pal *theme.Palette, title, right string, width int) string {
	if width <= 0 {
		return ""
	}
	if title == "" && right == "" {
		return pal.Ink(theme.RoleQuiet, strings.Repeat("─", width))
	}
	leftPart := "─ " + text.OneLine(title) + " "
	rightPart := ""
	if right != "" {
		rightPart = " " + text.OneLine(right) + " ─"
	}
	lw := text.Width(leftPart)
	rw := text.Width(rightPart)
	if rw > 0 && lw+rw+1 <= width {
		fill := strings.Repeat("─", width-lw-rw)
		return pal.Ink(theme.RoleQuiet, leftPart+fill+rightPart)
	}
	if lw+1 <= width {
		return pal.Ink(theme.RoleQuiet, leftPart+strings.Repeat("─", width-lw))
	}
	return pal.Ink(theme.RoleQuiet, text.Fit(leftPart, width))
}

func (tv *ThreadViewModel) renderFilePopup(pal *theme.Palette, maxRows int) []string {
	_, choices, open := tv.fileSuggestions()
	if !open || maxRows < 2 || tv.width <= 0 {
		return nil
	}
	p := &tv.files
	title := "Workspace files"
	switch {
	case p.kind == fileRoots:
		title = "Granted locations"
	case strings.HasPrefix(p.prefix, "~/"):
		title = "Backend home files"
	}
	if len(choices) > 0 {
		if len(choices) == 1 {
			title = fmt.Sprintf("%s · 1 match", title)
		} else {
			title = fmt.Sprintf("%s · %d matches", title, len(choices))
		}
		if p.partial {
			title += " · partial results"
		}
	}
	rightHint := "esc dismiss"
	if len(choices) > 0 {
		rightHint = "↑↓ move · ↵/tab complete · esc"
	}

	if len(choices) == 0 {
		status := "No matches · edit the path"
		switch {
		case p.waiting && p.query != "":
			status = "Searching workspace…"
		case p.waiting:
			status = "Fetching directory…"
		case p.failed:
			status = "Could not load paths · edit to retry"
		case p.partial:
			status = "No matches in scanned paths · narrow the query"
		}
		return []string{
			renderPopupRule(pal, title, rightHint, tv.width),
			text.Fit("  "+pal.Ink(theme.RoleQuiet, status), tv.width),
		}
	}

	bodyMax := min(8, maxRows-1)
	selected := max(0, min(p.selected, len(choices)-1))
	p.selected = selected
	start := 0
	if selected >= bodyMax {
		start = selected - bodyMax + 1
	}
	end := min(len(choices), start+bodyMax)

	out := make([]string, 0, 1+(end-start))
	paths := make([]string, 0, end-start)
	out = append(out, renderPopupRule(pal, title, rightHint, tv.width))
	for i := start; i < end; i++ {
		item := choices[i]
		paths = append(paths, item.Path)
		label := text.OneLine(item.Path)
		if item.Directory {
			label += "/"
		}
		detail := ""
		switch p.kind {
		case fileHome, fileAbsolute:
			label = strings.TrimPrefix(label, p.prefix)
		case fileRoots:
			label = "Workspace"
			if item.Path == homeRootChoice {
				label = "Backend home"
			}
			detail = text.OneLine(tv.rootChoicePath(item.Path))
		}
		mark := "  "
		if i == selected {
			mark = pal.Ink(theme.RoleCursor, "› ")
		}
		var row string
		if detail != "" {
			labelW := text.Width(label)
			maxDetail := tv.width - 2 - labelW - 3
			if maxDetail >= 4 {
				detailStr := truncateLeftPath(detail, maxDetail)
				left := mark + pal.Ink(theme.RoleStrong, label)
				right := pal.Ink(theme.RoleQuiet, detailStr) + " "
				row = joinLeftRight(left, right, tv.width)
			} else {
				row = text.Fit(mark+pal.Ink(theme.RoleStrong, text.Truncate(label, max(1, tv.width-3))), tv.width)
			}
		} else {
			maxLabel := max(1, tv.width-3)
			if text.Width(label) > maxLabel {
				label = truncateLeftPath(label, maxLabel)
			}
			row = text.Fit(mark+pal.Ink(theme.RoleStrong, label), tv.width)
		}
		if i == selected {
			row = pal.PaintSelectedRow(row, true)
		}
		out = append(out, row)
	}
	tv.filePopupPaths = paths
	return out
}
