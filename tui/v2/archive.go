package v2

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const archivePanelRows = 6

type threadArchiveBackend interface {
	SetThreadArchived(context.Context, sdk.ID, bool) error
}

type threadArchiveRequest struct {
	id       sdk.ID
	archived bool
}

type threadArchiveResultMsg struct {
	threadArchiveRequest
	err error
}

func (r threadArchiveRequest) verb() string {
	if r.archived {
		return "Archive"
	}
	return "Unarchive"
}

func (r threadArchiveRequest) blocked(store *Store) string {
	if store.Capabilities["threadDirectory"] != sdk.ThreadManagementVersion {
		return "Archive is unavailable on this backend"
	}
	info := store.Threads[r.id]
	if store.ActiveThreadID != r.id || info == nil || info.Archived == r.archived {
		return "Thread changed · reopen /archive"
	}
	if r.archived && store.IsRunning() {
		return "Wait for the run or compaction to finish"
	}
	return ""
}

func (m *Model) openThreadArchive() tea.Cmd {
	id := m.store.ActiveThreadID
	var notice string
	switch {
	case !id.Valid():
		notice = "Open a thread to archive it"
	case m.archivePending.Valid():
		notice = "Wait for the pending archive request"
	case m.store.Capabilities["threadDirectory"] != sdk.ThreadManagementVersion:
		notice = "Archive is unavailable on this backend"
	default:
		if _, ok := m.backend.(threadArchiveBackend); !ok {
			notice = "Archive is unavailable on this backend"
		} else if info := m.store.Threads[id]; info != nil {
			m.overlay.kind = OverlayThreadArchive
			m.overlay.archive = threadArchiveRequest{id: id, archived: !info.Archived}
			m.closeSubViews()
			return m.setFocus(FocusComposer)
		} else {
			notice = "Thread metadata not ready · try /archive again"
		}
	}
	m.store.Notice, m.store.NoticeRole = notice, theme.RoleWarning
	return nil
}

func (m *Model) confirmThreadArchive() tea.Cmd {
	r := m.overlay.archive
	if !m.overlay.archiveVisible || m.overlay.archiveNote != "" || m.archivePending.Valid() || r.blocked(m.store) != "" {
		return nil
	}
	b, ok := m.backend.(threadArchiveBackend)
	if !ok {
		return nil
	}
	m.archivePending = r.id
	m.overlay.archiveNote = r.verb() + " requested…"
	ctx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return threadArchiveResultMsg{r, b.SetThreadArchived(ctx, r.id, r.archived)}
	}
}

func (m *Model) finishThreadArchive(msg threadArchiveResultMsg) tea.Cmd {
	if !msg.id.Valid() || msg.id != m.archivePending {
		return nil
	}
	m.archivePending = ""
	m.dirWatch.stop()
	isSheet := m.overlay.Kind() == OverlayThreadArchive && m.overlay.archive == msg.threadArchiveRequest
	if msg.err != nil {
		notice := "Could not " + strings.ToLower(msg.verb()) + " thread · reopen /archive"
		var transport *sdk.TransportError
		unknown := errors.As(msg.err, &transport) && transport.Indeterminate
		switch {
		case unknown:
			notice = "Archive outcome unknown · check thread status"
		case sdk.IsCode(msg.err, "busy"):
			notice = "Wait for the run or compaction to finish"
		case sdk.IsCode(msg.err, "not_found"):
			notice = "Thread is no longer available"
		case sdk.IsCode(msg.err, "unsupported_capability"):
			notice = "Archive is unavailable on this backend"
		}
		if isSheet {
			m.overlay.archiveNote = notice
		} else if msg.id == m.store.ActiveThreadID {
			m.store.Notice, m.store.NoticeRole = notice, theme.RoleWarning
		}
		watch := m.syncDirectoryWatch()
		if unknown {
			return tea.Batch(watch, m.loadDirectoryCmd())
		}
		return watch
	}

	if info := m.store.Threads[msg.id]; info != nil {
		m.store.setThreadArchived(info, msg.archived)
	}
	if isSheet {
		m.overlay.Close()
	}
	if msg.id == m.store.ActiveThreadID {
		m.store.Notice, m.store.NoticeRole = "Thread "+strings.ToLower(msg.verb())+"d", theme.RoleSuccess
	}
	m.rail.Sync(m.store)
	return tea.Batch(m.syncDirectoryWatch(), m.loadDirectoryCmd())
}

// The confirmation uses the same shell as the other overlays, but docks
// inside the transcript so it never covers the status rule or composer.
func (m *Model) renderThreadArchive(width, height int, layout LayoutMode) []string {
	tv := &m.threadView
	tv.archiveDock = true
	defer func() { tv.archiveDock = false }()
	rows := tv.ViewLines(m.store, &m.palette, m.focus, m.now, layout)
	available := min(tv.vpHeight, max(0, height-tv.vpStartY))
	if available == 0 {
		m.overlay.archiveVisible = false
		return rows
	}
	end := tv.vpStartY + available
	panel := m.overlay.ViewLines(m.store, &m.palette, width, min(archivePanelRows, available))
	for i, line := range panel {
		rows[end-len(panel)+i] = theme.Surface(line, m.palette.PanelInk)
	}
	return rows
}

// archivePanelContent uses the shared overlay shell. Enter is only enabled
// after the shell could show the target and the full consequence.
func (o *OverlayModel) archivePanelContent(store *Store, pal *theme.Palette, width, height int) (title, right, footer string, body []string) {
	r := o.archive
	title, right = r.verb()+" thread?", "#"+string(r.id)
	detail := "Hide from lists; keep history and files"
	if !r.archived {
		detail = "Show the thread in lists again"
	}
	footer = "↵ " + r.verb() + " thread  esc back"
	o.archiveVisible = false
	if height < archivePanelRows || width < max(text.Width(title)+text.Width(right)+4, text.Width(detail)+2, text.Width(footer)+1) {
		title = "Enlarge to confirm"
		if width < text.Width(title)+4 {
			title = "Enlarge"
		}
		return title, "", "esc back", nil
	}
	note := o.archiveNote
	if note == "" {
		note = r.blocked(store)
	}
	role := theme.RoleQuiet
	if note != "" {
		detail, footer, role = note, "esc back", theme.RoleWarning
	} else {
		o.archiveVisible = true
	}
	body = []string{
		"  " + text.Truncate(store.ActiveThreadTitle(), width-2),
		"  " + pal.Ink(role, text.Truncate(detail, width-2)),
	}
	return title, right, footer, body
}
