package v2

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const maxThreadTitleRunes = 96

type threadRenameBackend interface {
	RenameThread(context.Context, sdk.ID, string) (string, error)
}

var _ threadRenameBackend = (*sdk.Client)(nil)

// StartRailRenameMsg asks the root model to begin inline renaming on a rail row.
type StartRailRenameMsg struct {
	ThreadID sdk.ID
	RowKey   string
}

// SubmitRailRenameMsg commits an edited thread title from the rail inline editor.
type SubmitRailRenameMsg struct {
	ThreadID sdk.ID
	Title    string
}

// CancelRailRenameMsg closes the rail inline editor without saving.
type CancelRailRenameMsg struct{}

type threadRenameResultMsg struct {
	id    sdk.ID
	title string
	err   error
}

// sanitizeThreadTitle cleans control/format characters and collapses runs of
// whitespace to single spaces, matching the backend's threadLabel normalization.
func sanitizeThreadTitle(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxThreadTitleRunes*4))
	for _, r := range raw {
		switch {
		case r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r):
			b.WriteByte(' ')
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(cleaned)
	if len(runes) > maxThreadTitleRunes {
		cleaned = string(runes[:maxThreadTitleRunes])
	}
	return cleaned
}

// sanitizeInlineInput filters a single-line key or paste fragment for the rail
// inline editor without collapsing trailing spaces while the user is typing.
// At most limit runes are returned (limit <= 0 defaults to maxThreadTitleRunes).
func sanitizeInlineInput(raw string, limit int) []rune {
	if limit <= 0 {
		limit = maxThreadTitleRunes
	}
	out := make([]rune, 0, min(len(raw), limit))
	for _, r := range raw {
		if len(out) >= limit {
			break
		}
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			out = append(out, ' ')
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			out = append(out, ' ')
		default:
			out = append(out, r)
		}
	}
	return out
}

func (m *Model) renameUnavailableReason() string {
	if m.renamePending.Valid() {
		return "Wait for the pending rename request"
	}
	if !m.store.Connected {
		return "Connecting…"
	}
	if m.store.Capabilities["intro"] != sdk.IntroActionsVersion {
		return "Rename is unavailable on this backend"
	}
	if _, ok := m.backend.(threadRenameBackend); !ok {
		return "Rename is unavailable on this backend"
	}
	return ""
}

func (m *Model) rawThreadTitle(id sdk.ID) string {
	if info := m.store.Threads[id]; info != nil {
		return sanitizeThreadTitle(info.Title)
	}
	return ""
}

func (m *Model) startRailRename(threadID sdk.ID, rowKey string) tea.Cmd {
	if !threadID.Valid() || rowKey == "" {
		return nil
	}
	if reason := m.renameUnavailableReason(); reason != "" {
		m.store.Notice, m.store.NoticeRole = reason, theme.RoleWarning
		return nil
	}
	m.store.Notice = ""
	m.rail.BeginRename(rowKey, threadID, m.rawThreadTitle(threadID))
	return nil
}

func (m *Model) submitThreadRename(id sdk.ID, title string) tea.Cmd {
	if !id.Valid() {
		return nil
	}
	if reason := m.renameUnavailableReason(); reason != "" {
		m.store.Notice, m.store.NoticeRole = reason, theme.RoleWarning
		return nil
	}
	title = sanitizeThreadTitle(title)
	if title == "" {
		m.store.Notice, m.store.NoticeRole = "Thread title cannot be empty", theme.RoleWarning
		return nil
	}
	if m.rawThreadTitle(id) == title {
		m.store.Notice = ""
		return nil
	}
	b := m.backend.(threadRenameBackend)
	m.renamePending = id
	ctx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		normalized, err := b.RenameThread(ctx, id, title)
		return threadRenameResultMsg{id: id, title: normalized, err: err}
	}
}

func (m *Model) finishThreadRename(msg threadRenameResultMsg) tea.Cmd {
	if !msg.id.Valid() || msg.id != m.renamePending {
		return nil
	}
	m.renamePending = ""
	if msg.err != nil {
		notice := "Could not rename thread"
		var transport *sdk.TransportError
		unknown := errors.As(msg.err, &transport) && transport.Indeterminate
		switch {
		case unknown:
			notice = "Rename outcome unknown · check thread title"
		case sdk.IsCode(msg.err, "not_found"):
			notice = "Thread is no longer available"
		case sdk.IsCode(msg.err, "invalid_request"):
			notice = "Invalid thread title"
		case sdk.IsCode(msg.err, "unsupported_capability"):
			notice = "Rename is unavailable on this backend"
		default:
			if detail := text.OneLine(msg.err.Error()); detail != "" {
				notice = "Rename failed: " + text.Truncate(detail, 48)
			}
		}
		m.store.Notice, m.store.NoticeRole = notice, theme.RoleWarning
		if unknown {
			return m.loadDirectoryCmd()
		}
		return nil
	}

	// Invalidate any stale in-flight directory listing so it cannot briefly overwrite the new title.
	m.dirSeq++
	m.store.SetThreadTitle(msg.id, msg.title)
	m.rail.SyncPreserveScroll(m.store)
	m.store.Notice, m.store.NoticeRole = "Thread renamed", theme.RoleSuccess
	return nil
}
