package v2

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const archivePanelRows = 7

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

// renderThreadArchive composites a centered rounded Lip Gloss confirmation
// dialog with pill buttons over the dimmed transcript backdrop, keeping the
// header, pill status bar, and framed composer visible.
func (m *Model) renderThreadArchive(width, height int, layout LayoutMode) []string {
	tv := &m.threadView
	tv.archiveDock = true
	defer func() { tv.archiveDock = false }()
	rows := tv.ViewLines(m.store, &m.palette, m.focus, m.now, layout)
	available := min(tv.vpHeight, max(0, height-tv.vpStartY))
	if available <= 0 {
		m.overlay.archiveVisible = false
		return rows
	}

	modalBlock := m.overlay.renderArchiveModal(m.store, &m.palette, width, available)
	return m.overlay.compositeCachedModal(rows, modalBlock, tv.FrameRev(), tv.vpStartY, available, width, &m.palette)
}

type archiveModalCacheKey struct {
	width    int
	avail    int
	themeRev uint64
	id       sdk.ID
	archived bool
	title    string
	note     string
	blocked  string
}

func (o *OverlayModel) renderArchiveModal(store *Store, pal *theme.Palette, width, available int) string {
	r := o.archive
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	threadTitle := store.ActiveThreadTitle()
	blocked := r.blocked(store)
	ck := archiveModalCacheKey{
		width:    width,
		avail:    available,
		themeRev: themeRev,
		id:       r.id,
		archived: r.archived,
		title:    threadTitle,
		note:     o.archiveNote,
		blocked:  blocked,
	}
	if o.archiveModalOK && o.archiveModalKey == ck {
		o.archiveVisible = o.archiveModalVis
		return o.archiveModalStr
	}

	st := pal.V2()
	titleText := r.verb() + " thread?"
	idBadge := st.BadgeCount.Render("#" + string(r.id))
	detail := "Hide from lists; keep history and files"
	if !r.archived {
		detail = "Show the thread in lists again"
	}
	note := o.archiveNote
	if note == "" {
		note = blocked
	}

	confirmLabel := "↵ " + r.verb() + " thread"
	cancelLabel := "esc back"

	var primaryBtn string
	if note == "" {
		if r.archived {
			primaryBtn = st.ButtonWarning.Render(confirmLabel)
		} else {
			primaryBtn = st.ButtonPrimary.Render(confirmLabel)
		}
	}
	cancelBtn := st.ButtonSecondary.Render(cancelLabel)
	buttons := cancelBtn
	if primaryBtn != "" {
		buttons = primaryBtn + "  " + cancelBtn
	}

	headerLine := st.ModalTitle.Render(titleText) + "  " + idBadge
	boxMaxW := max(20, min(width-4, 62))
	innerW := max(12, boxMaxW-6) // border (2) + horizontal padding (4)

	o.archiveVisible = false
	minContentW := max(text.Width(headerLine), text.Width(detail), text.Width(buttons))
	// Confirm is only allowed when the entire consequence text, header, and buttons
	// fit untruncated inside innerW AND the rendered box fits in (width, available).
	if available < archivePanelRows || width < minContentW+6 || minContentW > innerW {
		msg := "Enlarge to confirm"
		if width < text.Width(msg)+6 {
			msg = "Enlarge"
		}
		compact := paintModalSurface(st.ModalBox.Padding(0, 1).Render(
			lipgloss.JoinVertical(lipgloss.Center, st.ModalTitle.Render(msg), st.ModalMuted.Render("esc back")),
		), pal)
		o.archiveModalKey = ck
		o.archiveModalStr = compact
		o.archiveModalVis = false
		o.archiveModalOK = true
		return compact
	}

	var detailLine string
	if note != "" {
		detailLine = pal.Ink(theme.RoleWarning, text.Truncate(note, innerW))
	} else {
		detailLine = st.ModalMuted.Render(detail)
		o.archiveVisible = true
	}
	targetLine := st.ModalBody.Render(text.Truncate(threadTitle, innerW))

	content := lipgloss.JoinVertical(
		lipgloss.Center,
		headerLine,
		"",
		targetLine,
		detailLine,
		"",
		buttons,
	)
	rendered := paintModalSurface(st.ModalBox.Render(content), pal)
	// Final fit check on rendered height/width before allowing Enter confirmation.
	if len(strings.Split(rendered, "\n")) > available || blockWidth(rendered) > width {
		o.archiveVisible = false
		msg := "Enlarge to confirm"
		if width < text.Width(msg)+6 {
			msg = "Enlarge"
		}
		rendered = paintModalSurface(st.ModalBox.Padding(0, 1).Render(
			lipgloss.JoinVertical(lipgloss.Center, st.ModalTitle.Render(msg), st.ModalMuted.Render("esc back")),
		), pal)
	}

	o.archiveModalKey = ck
	o.archiveModalStr = rendered
	o.archiveModalVis = o.archiveVisible
	o.archiveModalOK = true
	return rendered
}
