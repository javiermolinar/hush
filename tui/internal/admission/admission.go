// Package admission owns the UI-neutral request and native Stop lifecycle.
// Payloads are opaque shell snapshots: composers, backend calls, and message
// routing deliberately remain outside this package.
package admission

import (
	"errors"
	"slices"

	"github.com/javiermolinar/hush/sdk"
)

// Phase is the local state of a keyed admission request.
type Phase uint8

const (
	Ready Phase = iota
	InFlight
	Rejected
	Indeterminate
)

// Request retains one exact payload until admission is definite. OriginID is
// the shell-owned restoration target; ThreadID can initially be empty while a
// shell creates the first thread.
type Request[T any] struct {
	Key      string
	OriginID sdk.ID
	ThreadID sdk.ID
	Payload  T

	phase Phase
}

// Phase reports the request's current lifecycle phase.
func (r *Request[T]) Phase() Phase { return r.phase }

// Candidate is a shell snapshot requesting admission. Key generation remains
// in the shell.
type Candidate[T any] struct {
	Key      string
	OriginID sdk.ID
	ThreadID sdk.ID
	Payload  T
}

// Receipt is admitted receipt evidence and its exact shell payload.
type Receipt[T any] struct {
	SubmissionID sdk.ID
	OriginID     sdk.ID
	ThreadID     sdk.ID
	Payload      T
}

// Result classifies an admission reply. A successful result without valid
// thread and submission IDs is treated as indeterminate, never as evidence.
type Result struct {
	Kind         ResultKind
	SubmissionID sdk.ID
	// StopCandidate controls whether this admitted receipt is eligible for the
	// shell's native Stop snapshot. It has no effect on admission settlement.
	StopCandidate bool
}

// ResultKind classifies admission settlement without interpreting shell errors.
type ResultKind uint8

const (
	DefiniteFailure ResultKind = iota
	IndeterminateFailure
	Admitted
)

// Settlement describes the transition applied by Settle.
type Settlement[T any] struct {
	Request Request[T]
	Receipt Receipt[T]
	Evicted bool
}

// Ledger is a single-threaded state machine. It performs no I/O and starts no
// goroutines; callers invoke it only from their UI update loop.
type Ledger[T any] struct {
	pending  map[string]*Request[T]
	receipts map[sdk.ID][]Receipt[T]
}

// New constructs an empty ledger with the native Stop candidate bound.
func New[T any]() *Ledger[T] {
	return &Ledger[T]{pending: make(map[string]*Request[T]), receipts: make(map[sdk.ID][]Receipt[T])}
}

// Remember finds an identical retry before adding a candidate. Only definite
// failures for the same origin are retired by a different input. A key already
// associated with a different request returns nil rather than overwriting it.
func (l *Ledger[T]) Remember(candidate Candidate[T], same func(a, b T) bool) *Request[T] {
	if candidate.Key == "" {
		return nil
	}
	matches := func(r *Request[T]) bool {
		return r.ThreadID == candidate.ThreadID && same(r.Payload, candidate.Payload)
	}
	if r := l.pending[candidate.Key]; r != nil {
		if matches(r) {
			return r
		}
		return nil
	}
	for _, r := range l.pending {
		if r.phase != InFlight && matches(r) {
			return r
		}
	}
	for key, r := range l.pending {
		if r.phase == Rejected && r.OriginID == candidate.OriginID {
			delete(l.pending, key)
		}
	}
	r := &Request[T]{
		Key: candidate.Key, OriginID: candidate.OriginID, ThreadID: candidate.ThreadID,
		Payload: candidate.Payload,
	}
	l.pending[r.Key] = r
	return r
}

// Pending returns the retained request, or nil after definite admission.
func (l *Ledger[T]) Pending(key string) *Request[T] { return l.pending[key] }

// PendingCount reports the number of retained, not-yet-admitted requests.
func (l *Ledger[T]) PendingCount() int { return len(l.pending) }

// Begin marks a retained request in flight and returns a detached bookkeeping
// snapshot. The payload itself remains shell-owned and should be immutable.
func (l *Ledger[T]) Begin(key string) (Request[T], bool) {
	r := l.pending[key]
	if r == nil || r.phase == InFlight {
		return Request[T]{}, false
	}
	r.phase = InFlight
	return *r, true
}

// BindThread records a thread materialized by shell-owned creation and makes
// the request ready for its next admission attempt.
func (l *Ledger[T]) BindThread(key string, threadID sdk.ID) (*Request[T], bool) {
	r := l.pending[key]
	if r == nil || r.phase != InFlight || !threadID.Valid() || r.ThreadID != "" && r.ThreadID != threadID {
		return nil, false
	}
	r.ThreadID = threadID
	if r.OriginID == "" {
		r.OriginID = threadID
	}
	r.phase = Ready
	return r, true
}

// Settle applies exactly one reply to an in-flight request. Definite and
// indeterminate failures retain their key and payload; only definite admission
// creates receipt evidence.
func (l *Ledger[T]) Settle(key string, threadID sdk.ID, result Result) (Settlement[T], bool) {
	r := l.pending[key]
	if r == nil || r.phase != InFlight || r.ThreadID != "" && r.ThreadID != threadID {
		return Settlement[T]{}, false
	}
	if result.Kind == Admitted && (!threadID.Valid() || !result.SubmissionID.Valid()) {
		result.Kind = IndeterminateFailure
	}
	if r.ThreadID == "" && threadID.Valid() {
		r.ThreadID = threadID
		if r.OriginID == "" {
			r.OriginID = threadID
		}
	}
	settled := Settlement[T]{Request: *r}
	switch result.Kind {
	case DefiniteFailure:
		r.phase = Rejected
		settled.Request = *r
		return settled, true
	case IndeterminateFailure:
		r.phase = Indeterminate
		settled.Request = *r
		return settled, true
	case Admitted:
		receipt := Receipt[T]{
			SubmissionID: result.SubmissionID, OriginID: r.OriginID, ThreadID: r.ThreadID, Payload: r.Payload,
		}
		rows := l.receipts[r.ThreadID]
		if result.StopCandidate && len(rows) == sdk.StopCandidateLimit {
			copy(rows, rows[1:])
			rows = rows[:len(rows)-1]
			settled.Evicted = true
		}
		if result.StopCandidate {
			l.receipts[r.ThreadID] = append(rows, receipt)
		}
		delete(l.pending, key)
		settled.Request = *r
		settled.Receipt = receipt
		return settled, true
	default:
		return Settlement[T]{}, false
	}
}

// ReceiptCount reports retained Stop evidence for a thread.
func (l *Ledger[T]) ReceiptCount(threadID sdk.ID) int { return len(l.receipts[threadID]) }

// ForgetThread drops shell state after owner teardown. Durable work is not
// affected.
func (l *Ledger[T]) ForgetThread(threadID sdk.ID) {
	delete(l.receipts, threadID)
	for key, r := range l.pending {
		if r.OriginID == threadID || r.ThreadID == threadID {
			delete(l.pending, key)
		}
	}
}

// StopSnapshot is the ordered, immutable candidate set for one native Stop.
type StopSnapshot[T any] struct {
	ThreadID sdk.ID
	Receipts []Receipt[T]
}

// IDs returns native Stop candidates in request order.
func (s StopSnapshot[T]) IDs() []sdk.ID {
	ids := make([]sdk.ID, len(s.Receipts))
	for i, receipt := range s.Receipts {
		ids[i] = receipt.SubmissionID
	}
	return ids
}

// SnapshotStop captures current receipt evidence. Admissions completed after
// this snapshot are not part of its later settlement.
func (l *Ledger[T]) SnapshotStop(threadID sdk.ID) StopSnapshot[T] {
	return StopSnapshot[T]{ThreadID: threadID, Receipts: slices.Clone(l.receipts[threadID])}
}

// StopSettlement selects restoration candidates from a definitive native Stop.
type StopSettlement[T any] struct {
	Withdrawn []Receipt[T]
	Unknown   []Receipt[T]
}

// SettleStop retains all evidence after a failed or indeterminate Stop. A
// definitive result prunes only its checked snapshot, preserving admissions
// that completed while Stop was in flight. Only matched withdrawn outcomes are
// eligible for shell restoration.
func (l *Ledger[T]) SettleStop(snapshot StopSnapshot[T], result sdk.StopResult, definitive bool) StopSettlement[T] {
	if !definitive {
		return StopSettlement[T]{}
	}
	if len(snapshot.Receipts) != 0 {
		checked := make(map[sdk.ID]bool, len(snapshot.Receipts))
		for _, receipt := range snapshot.Receipts {
			checked[receipt.SubmissionID] = true
		}
		l.receipts[snapshot.ThreadID] = slices.DeleteFunc(l.receipts[snapshot.ThreadID], func(receipt Receipt[T]) bool {
			return checked[receipt.SubmissionID]
		})
	}
	var settled StopSettlement[T]
	for i, receipt := range snapshot.Receipts {
		if i >= len(result.Candidates) || result.Candidates[i].SubmissionID != receipt.SubmissionID {
			settled.Unknown = append(settled.Unknown, receipt)
			continue
		}
		switch result.Candidates[i].Outcome {
		case sdk.Withdrawn:
			settled.Withdrawn = append(settled.Withdrawn, receipt)
		case sdk.NotWithdrawn:
		default:
			settled.Unknown = append(settled.Unknown, receipt)
		}
	}
	return settled
}

// IsIndeterminate reports whether an SDK call may have committed without a
// usable reply. Unkeyed mutations must not be replayed in that state.
func IsIndeterminate(err error) bool {
	var transport *sdk.TransportError
	return errors.As(err, &transport) && transport.Indeterminate
}
