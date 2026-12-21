package sdk

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

// compactEntry replaces a full wire map[string]any in r.tree["window"]["entries"]
// with its ID and canonical content digest so Replica does not retain a duplicate
// parsed tree alongside r.snapshot.State.Window.Entries.
type compactEntry struct {
	id          ID
	hash        [32]byte
	emptyErrors []int // message indices that carried an explicit "error": ""
}

func (c *compactEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID   ID     `json:"id"`
		Hash string `json:"hash"`
	}{c.id, fmt.Sprintf("%x", c.hash)})
}

type Replica struct {
	tree        map[string]any
	snapshot    Snapshot
	stale       bool
	streamDirty bool     // r.tree["streaming"] lags behind r.snapshot.State.Streaming
	streamBufs  [][]byte // append-only buffers backing published streaming block strings
}

func (r *Replica) Current() (Snapshot, bool) { return r.snapshot, r.tree != nil && !r.stale }

// Install atomically replaces any old feed. Install and Apply are for a single owner,
// such as a connection reader, rather than concurrent callers.
func (r *Replica) Install(raw json.RawMessage, epoch string, thread ID) error {
	v, err := parseJSON(raw)
	if err != nil {
		return err
	}
	return r.install(v, epoch, thread)
}

func (r *Replica) install(v any, epoch string, thread ID) error {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 4 {
		return ErrProtocol
	}
	sid, _ := m["subscriptionId"].(string)
	gotEpoch, _ := m["epoch"].(string)
	rev, revOK := asUint(m["rev"])
	if !token(sid) || !token(epoch) || gotEpoch != epoch || !revOK || rev != 0 || sid == r.snapshot.SubscriptionID {
		return ErrProtocol
	}
	tree, ok := m["state"].(map[string]any)
	if !ok {
		return ErrProtocol
	}
	state, err := decodeState(tree, thread)
	if err != nil {
		return err
	}
	r.tree = compactWindowEntries(tree, state.Window.Entries)
	r.stale = false
	r.streamDirty = false
	r.streamBufs = nil
	r.snapshot = Snapshot{SubscriptionID: sid, Epoch: epoch, State: state}
	return nil
}

// Apply accepts a patch or state_end. Other subscription IDs are ignored. Matching-feed
// errors are atomic and return ErrStale; only a fresh Install can recover the replica.
func (r *Replica) Apply(raw json.RawMessage) (changed bool, err error) {
	if matched, changed, err := r.tryApplyRawStreamAppend(raw); matched {
		return changed, err
	}
	v, err := parseJSON(raw)
	if err != nil {
		r.stale = true
		return false, ErrStale
	}
	return r.apply(v)
}

func (r *Replica) invalid() (bool, error) {
	r.stale = true
	return false, ErrStale
}

// tryApplyRawStreamAppend parses and applies a single-op streaming text/thinking
// token append directly from raw JSON bytes without building an intermediate
// map[string]any tree or cloning r.tree containers. Returns matched=false for any
// non-matching or malformed frame so the caller falls back to full parseJSON+apply.
func (r *Replica) tryApplyRawStreamAppend(raw []byte) (matched, changed bool, err error) {
	p, ok := parseStreamAppendPatch(raw)
	if !ok {
		return false, false, nil
	}
	if !token(p.sid) {
		changed, err = r.invalid()
		return true, changed, err
	}
	if r.tree == nil || p.sid != r.snapshot.SubscriptionID {
		return true, false, nil
	}
	if r.stale || p.epoch != r.snapshot.Epoch || p.baseRev != r.snapshot.Rev || p.nextRev <= p.baseRev {
		changed, err = r.invalid()
		return true, changed, err
	}
	if !r.applyStreamAppendBytes(p.blockIndex, p.suffix, p.nextRev) {
		return false, false, nil
	}
	return true, true, nil
}

func (r *Replica) applyStreamAppendBytes(index uint64, suffix []byte, nextRev uint64) bool {
	prev := r.snapshot.State.Streaming
	if prev == nil || index >= uint64(len(prev.Blocks)) {
		return false
	}
	switch prev.Blocks[index].Type {
	case "text", "thinking":
	default:
		return false
	}
	i := int(index)
	prevText := prev.Blocks[i].Text
	var newText string
	if len(suffix) == 0 {
		newText = prevText
	} else {
		if len(r.streamBufs) <= i {
			grown := make([][]byte, i+1)
			copy(grown, r.streamBufs)
			r.streamBufs = grown
		}
		buf := r.streamBufs[i]
		// Only append into the existing backing buffer when it still matches prevText
		// byte-for-byte at the same base pointer; previously published Snapshots only
		// reference buf[:len(prevText)] which is never overwritten.
		if cap(buf) == 0 || len(buf) != len(prevText) || (len(prevText) > 0 && unsafe.SliceData(buf) != unsafe.StringData(prevText)) {
			capHint := max(256, len(prevText)+len(suffix)+256)
			buf = make([]byte, len(prevText), capHint)
			copy(buf, prevText)
		}
		buf = append(buf, suffix...)
		r.streamBufs[i] = buf
		newText = unsafe.String(unsafe.SliceData(buf), len(buf))
	}
	next := *prev
	next.Blocks = slices.Clone(prev.Blocks)
	next.Blocks[i].Text = newText
	r.snapshot.State.Streaming = &next
	r.snapshot.Rev = nextRev
	r.streamDirty = true
	return true
}

func (r *Replica) apply(v any) (bool, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return r.invalid()
	}
	sid, _ := m["subscriptionId"].(string)
	if !token(sid) {
		return r.invalid()
	}
	if r.tree == nil || sid != r.snapshot.SubscriptionID {
		return false, nil
	}
	if r.stale || m["epoch"] != r.snapshot.Epoch {
		return r.invalid()
	}
	typ, _ := m["type"].(string)
	if typ == "state_end" {
		return r.invalid()
	}
	base, okBase := asUint(m["baseRev"])
	next, okNext := asUint(m["nextRev"])
	ops, okOps := m["ops"].([]any)
	if typ != "patch" || !okBase || !okNext || base != r.snapshot.Rev || next <= base || !okOps || len(m) != 6 {
		return r.invalid()
	}
	// These envelope checks and the exact single append tuple cover the
	// patch schema on the token path, without trying every oneOf branch.
	index, suffix, isToken := streamAppendTuple(ops)
	if isToken && r.applyStreamAppendBytes(index, unsafe.Slice(unsafe.StringData(suffix), len(suffix)), next) {
		return true, nil
	}
	if !isToken && schemaCheck("patch", m) != nil {
		return r.invalid()
	}
	baseTree := r.tree
	if r.streamDirty {
		baseTree = syncStreamingTree(baseTree, r.snapshot.State.Streaming)
	}
	if opsNeedExpandedEntries(ops) {
		baseTree = expandWindowEntries(baseTree, r.snapshot.State.Window.Entries)
	}
	tree, err := applyOps(baseTree, ops)
	if err != nil {
		return r.invalid()
	}
	state, compacted, err := decodePatchedState(baseTree, tree, ops, r.snapshot.State)
	if err != nil {
		expanded := expandWindowEntries(tree, r.snapshot.State.Window.Entries)
		state, err = decodeState(expanded, r.snapshot.State.Thread.ID)
		if err != nil {
			return r.invalid()
		}
		compacted = compactWindowEntries(expanded, state.Window.Entries)
	}
	r.tree = compacted
	r.streamDirty = false
	r.streamBufs = nil
	r.snapshot.State = state
	r.snapshot.Rev = next
	return true, nil
}

// materializeTree returns an expanded wire tree reflecting any lazy streaming
// appends and compacted window entries, without mutating r.tree.
func (r *Replica) materializeTree() map[string]any {
	if r.tree == nil {
		return nil
	}
	tree := r.tree
	if r.streamDirty {
		tree = syncStreamingTree(tree, r.snapshot.State.Streaming)
	}
	return expandWindowEntries(tree, r.snapshot.State.Window.Entries)
}

func syncStreamingTree(tree map[string]any, streaming *Streaming) map[string]any {
	if streaming == nil {
		return tree
	}
	rawStream, ok := tree["streaming"].(map[string]any)
	if !ok {
		return tree
	}
	rawBlocks, ok := rawStream["blocks"].([]any)
	if !ok || len(rawBlocks) != len(streaming.Blocks) {
		return tree
	}
	var newBlocks []any
	for i, b := range streaming.Blocks {
		if b.Type != "text" && b.Type != "thinking" {
			continue
		}
		bm, ok := rawBlocks[i].(map[string]any)
		if !ok {
			continue
		}
		if cur, ok := bm["text"].(string); ok && cur == b.Text {
			continue
		}
		if newBlocks == nil {
			newBlocks = slices.Clone(rawBlocks)
		}
		nb := maps.Clone(bm)
		nb["text"] = b.Text
		newBlocks[i] = nb
	}
	if newBlocks == nil {
		return tree
	}
	ns := maps.Clone(rawStream)
	ns["blocks"] = newBlocks
	nt := maps.Clone(tree)
	nt["streaming"] = ns
	return nt
}

func opsNeedExpandedEntries(ops []any) bool {
	for _, raw := range ops {
		op, ok := raw.([]any)
		if !ok || len(op) < 2 {
			continue
		}
		code, _ := op[0].(string)
		if code == "r" {
			continue
		}
		path, ok := op[1].([]any)
		if !ok || len(path) < 3 {
			continue
		}
		if path[0] == "window" && path[1] == "entries" {
			if len(path) == 3 && (code == "s" || code == "d") {
				continue
			}
			return true
		}
	}
	return false
}

func compactWindowEntries(tree map[string]any, entries []Entry) map[string]any {
	w, ok := tree["window"].(map[string]any)
	if !ok {
		return tree
	}
	rawEntries, ok := w["entries"].([]any)
	if !ok || len(rawEntries) != len(entries) {
		return tree
	}
	compacted := make([]any, len(rawEntries))
	for i, raw := range rawEntries {
		if ce, ok := raw.(*compactEntry); ok {
			compacted[i] = ce
			continue
		}
		compacted[i] = &compactEntry{
			id:          entries[i].ID,
			hash:        entryDigest(raw),
			emptyErrors: explicitEmptyErrorIndices(raw),
		}
	}
	nw := maps.Clone(w)
	nw["entries"] = compacted
	nt := maps.Clone(tree)
	nt["window"] = nw
	return nt
}

func expandWindowEntries(tree map[string]any, prev []Entry) map[string]any {
	w, ok := tree["window"].(map[string]any)
	if !ok {
		return tree
	}
	rawEntries, ok := w["entries"].([]any)
	if !ok {
		return tree
	}
	hasCompact := false
	for _, raw := range rawEntries {
		if _, ok := raw.(*compactEntry); ok {
			hasCompact = true
			break
		}
	}
	if !hasCompact {
		return tree
	}
	byID := make(map[ID]Entry, len(prev))
	for _, e := range prev {
		byID[e.ID] = e
	}
	expanded := make([]any, len(rawEntries))
	for i, raw := range rawEntries {
		if ce, ok := raw.(*compactEntry); ok {
			if e, found := byID[ce.id]; found {
				expanded[i] = entryToTree(e, ce.emptyErrors)
				continue
			}
		}
		expanded[i] = raw
	}
	nw := maps.Clone(w)
	nw["entries"] = expanded
	nt := maps.Clone(tree)
	nt["window"] = nw
	return nt
}

func explicitEmptyErrorIndices(raw any) []int {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	msgs, ok := m["messages"].([]any)
	if !ok {
		return nil
	}
	var out []int
	for i, item := range msgs {
		mm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if errVal, present := mm["error"]; present {
			if s, ok := errVal.(string); ok && s == "" {
				out = append(out, i)
			}
		}
	}
	return out
}

func entryToTree(e Entry, emptyErrors []int) map[string]any {
	msgs := make([]any, len(e.Messages))
	for i, m := range e.Messages {
		blks := make([]any, len(m.Blocks))
		for j, b := range m.Blocks {
			switch b.Type {
			case "text", "thinking":
				blks[j] = map[string]any{"type": b.Type, "text": b.Text}
			case "toolCall":
				var args any
				if len(b.Arguments) > 0 {
					args, _ = parseJSON(b.Arguments)
				}
				blks[j] = map[string]any{"type": "toolCall", "id": b.ID, "name": b.Name, "arguments": args}
			case "omitted":
				blks[j] = map[string]any{"type": "omitted", "kind": b.Kind}
			}
		}
		mm := map[string]any{
			"role":        m.Role,
			"timestampMs": json.Number(strconv.FormatUint(m.TimestampMS, 10)),
			"blocks":      blks,
		}
		if m.StopReason != "" {
			mm["stopReason"] = m.StopReason
		}
		if m.Error != "" || slices.Contains(emptyErrors, i) {
			mm["error"] = m.Error
		}
		if m.CallID != "" {
			mm["callId"] = m.CallID
		}
		if m.Name != "" {
			mm["name"] = m.Name
		}
		if m.IsError != nil {
			mm["isError"] = *m.IsError
		}
		msgs[i] = mm
	}
	out := map[string]any{
		"id":       string(e.ID),
		"threadId": string(e.ThreadID),
		"kind":     e.Kind,
		"messages": msgs,
	}
	if e.HeadEntryID != nil {
		out["headEntryId"] = string(*e.HeadEntryID)
	}
	return out
}

func entryDigest(v any) [32]byte {
	h := sha256.New()
	hashJSONValue(h, v)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func hashJSONValue(h hash.Hash, v any) {
	var lenBuf [8]byte
	writeLen := func(n int) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	switch x := v.(type) {
	case nil:
		_, _ = h.Write([]byte{'N'})
	case bool:
		if x {
			_, _ = h.Write([]byte{'T'})
		} else {
			_, _ = h.Write([]byte{'F'})
		}
	case json.Number:
		_, _ = h.Write([]byte{'#'})
		writeLen(len(x))
		_, _ = h.Write([]byte(x))
	case string:
		_, _ = h.Write([]byte{'S'})
		writeLen(len(x))
		_, _ = h.Write(unsafe.Slice(unsafe.StringData(x), len(x)))
	case []any:
		_, _ = h.Write([]byte{'['})
		writeLen(len(x))
		for _, elem := range x {
			hashJSONValue(h, elem)
		}
	case map[string]any:
		_, _ = h.Write([]byte{'{'})
		writeLen(len(x))
		var small [8]string
		var ks []string
		if len(x) <= len(small) {
			ks = small[:0]
		} else {
			ks = make([]string, 0, len(x))
		}
		for k := range x {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		for _, k := range ks {
			writeLen(len(k))
			_, _ = h.Write(unsafe.Slice(unsafe.StringData(k), len(k)))
			hashJSONValue(h, x[k])
		}
	case *compactEntry:
		_, _ = h.Write([]byte{'C'})
		_, _ = h.Write(x.hash[:])
	}
}

type streamAppendPatch struct {
	epoch      string
	sid        string
	baseRev    uint64
	nextRev    uint64
	blockIndex uint64
	suffix     []byte
}

// parseStreamAppendPatch parses a single-op streaming text/thinking append patch
// directly from raw JSON bytes. Any syntax variation or non-matching shape returns
// ok=false so the caller falls back to full parseJSON+apply.
func parseStreamAppendPatch(data []byte) (streamAppendPatch, bool) {
	var out streamAppendPatch
	if !utf8.Valid(data) || !escapedUTF16(data) {
		return out, false
	}
	s := jsonScanner{b: data}
	s.skipWS()
	if s.pos >= len(s.b) || s.b[s.pos] != '{' {
		return out, false
	}
	s.pos++
	const (
		bitType = 1 << iota
		bitEpoch
		bitSID
		bitBase
		bitNext
		bitOps
		allBits = bitType | bitEpoch | bitSID | bitBase | bitNext | bitOps
	)
	var seen uint8
	for {
		s.skipWS()
		if s.pos >= len(s.b) || s.b[s.pos] != '"' {
			return out, false
		}
		keyRaw, keyEsc, err := s.scanString()
		if err != nil || keyEsc {
			return out, false
		}
		key := keyRaw[1 : len(keyRaw)-1]
		s.skipWS()
		if s.pos >= len(s.b) || s.b[s.pos] != ':' {
			return out, false
		}
		s.pos++
		s.skipWS()
		switch string(key) {
		case "type":
			if seen&bitType != 0 {
				return out, false
			}
			raw, esc, err := s.scanString()
			if err != nil || esc || string(raw) != `"patch"` {
				return out, false
			}
			seen |= bitType
		case "epoch":
			if seen&bitEpoch != 0 {
				return out, false
			}
			raw, esc, err := s.scanString()
			if err != nil || esc {
				return out, false
			}
			out.epoch = string(raw[1 : len(raw)-1])
			seen |= bitEpoch
		case "subscriptionId":
			if seen&bitSID != 0 {
				return out, false
			}
			raw, esc, err := s.scanString()
			if err != nil || esc {
				return out, false
			}
			out.sid = string(raw[1 : len(raw)-1])
			seen |= bitSID
		case "baseRev":
			if seen&bitBase != 0 {
				return out, false
			}
			n, ok := s.scanSafeUint()
			if !ok {
				return out, false
			}
			out.baseRev = n
			seen |= bitBase
		case "nextRev":
			if seen&bitNext != 0 {
				return out, false
			}
			n, ok := s.scanSafeUint()
			if !ok {
				return out, false
			}
			out.nextRev = n
			seen |= bitNext
		case "ops":
			if seen&bitOps != 0 {
				return out, false
			}
			idx, suffix, ok := s.scanStreamAppendOps()
			if !ok {
				return out, false
			}
			out.blockIndex = idx
			out.suffix = suffix
			seen |= bitOps
		default:
			return out, false
		}
		s.skipWS()
		if s.pos >= len(s.b) {
			return out, false
		}
		if s.b[s.pos] == '}' {
			s.pos++
			break
		}
		if s.b[s.pos] != ',' {
			return out, false
		}
		s.pos++
	}
	if seen != allBits {
		return out, false
	}
	s.skipWS()
	return out, s.pos == len(s.b)
}

func (s *jsonScanner) scanSafeUint() (uint64, bool) {
	if s.pos >= len(s.b) {
		return 0, false
	}
	c := s.b[s.pos]
	if c == '0' {
		s.pos++
		if s.pos < len(s.b) {
			next := s.b[s.pos]
			if (next >= '0' && next <= '9') || next == '.' || next == 'e' || next == 'E' {
				return 0, false
			}
		}
		return 0, true
	}
	if c < '1' || c > '9' {
		return 0, false
	}
	var n uint64
	for s.pos < len(s.b) {
		d := s.b[s.pos]
		if d >= '0' && d <= '9' {
			if n > (maxSafe-uint64(d-'0'))/10 {
				return 0, false
			}
			n = n*10 + uint64(d-'0')
			s.pos++
			continue
		}
		if d == '.' || d == 'e' || d == 'E' {
			return 0, false
		}
		break
	}
	return n, true
}

func (s *jsonScanner) expectByte(c byte) bool {
	s.skipWS()
	if s.pos >= len(s.b) || s.b[s.pos] != c {
		return false
	}
	s.pos++
	return true
}

func (s *jsonScanner) expectLiteralString(want string) bool {
	s.skipWS()
	if s.pos >= len(s.b) || s.b[s.pos] != '"' {
		return false
	}
	raw, esc, err := s.scanString()
	return err == nil && !esc && string(raw[1:len(raw)-1]) == want
}

// scanStreamAppendOps matches [["a",["streaming","blocks",<index>,"text"],<suffix>]].
func (s *jsonScanner) scanStreamAppendOps() (uint64, []byte, bool) {
	if !s.expectByte('[') || !s.expectByte('[') {
		return 0, nil, false
	}
	if !s.expectLiteralString("a") || !s.expectByte(',') || !s.expectByte('[') {
		return 0, nil, false
	}
	if !s.expectLiteralString("streaming") || !s.expectByte(',') || !s.expectLiteralString("blocks") || !s.expectByte(',') {
		return 0, nil, false
	}
	s.skipWS()
	index, ok := s.scanSafeUint()
	if !ok || !s.expectByte(',') || !s.expectLiteralString("text") || !s.expectByte(']') || !s.expectByte(',') {
		return 0, nil, false
	}
	s.skipWS()
	if s.pos >= len(s.b) || s.b[s.pos] != '"' {
		return 0, nil, false
	}
	raw, esc, err := s.scanString()
	if err != nil {
		return 0, nil, false
	}
	var suffix []byte
	if !esc {
		suffix = raw[1 : len(raw)-1]
	} else {
		var unescaped string
		if err := json.Unmarshal(raw, &unescaped); err != nil {
			return 0, nil, false
		}
		suffix = []byte(unescaped)
	}
	if !s.expectByte(']') || !s.expectByte(']') {
		return 0, nil, false
	}
	return index, suffix, true
}

// decodePatchedState runs only after applyOps succeeds. Untouched fields retain
// both their wire values and their already-validated typed values. Anything
// outside this decomposition is left to the full decoder.
func decodePatchedState(before, tree map[string]any, ops []any, prev State) (State, map[string]any, error) {
	if !keys(tree, "thread", "agent", "usage", "window", "tools", "queue", "compactions") {
		return State{}, nil, ErrProtocol
	}
	touched := make(map[string]struct{})
	for _, raw := range ops {
		op := raw.([]any)
		code := op[0].(string)
		if code == "r" {
			return State{}, nil, ErrProtocol
		}
		path := op[1].([]any)
		key := path[0].(string) // a successful edit of the root map requires a string
		if key == "window" && !windowMembershipOp(code, path) {
			return State{}, nil, ErrProtocol
		}
		touched[key] = struct{}{}
	}

	next := prev
	outTree := tree
	for key := range touched {
		var err error
		switch key {
		case "thread":
			err = decodeProperty(tree, key, &next.Thread)
		case "agent":
			err = decodeProperty(tree, key, &next.Agent)
		case "usage":
			err = decodeProperty(tree, key, &next.Usage)
		case "window":
			var compactedWindow map[string]any
			next.Window, compactedWindow, err = decodeWindow(before["window"], tree[key], prev.Window)
			if err == nil {
				outTree = maps.Clone(outTree)
				outTree["window"] = compactedWindow
			}
		case "tools":
			err = decodeProperty(tree, key, &next.Tools)
		case "queue":
			err = decodeProperty(tree, key, &next.Queue)
		case "compactions":
			err = decodeProperty(tree, key, &next.Compactions)
		case "compactionFailure":
			err = decodeProperty(tree, key, &next.CompactionFailure)
		case "run":
			err = decodeProperty(tree, key, &next.Run)
		case "failure":
			err = decodeProperty(tree, key, &next.Failure)
		case "streaming":
			err = decodeProperty(tree, key, &next.Streaming)
		default:
			return State{}, nil, ErrProtocol
		}
		if err != nil {
			return State{}, nil, err
		}
	}
	if next.Thread.ID != prev.Thread.ID {
		return State{}, nil, ErrProtocol
	}
	return next, outTree, nil
}

func streamAppendTuple(ops []any) (uint64, string, bool) {
	if len(ops) != 1 {
		return 0, "", false
	}
	op, ok := ops[0].([]any)
	if !ok || len(op) != 3 || op[0] != "a" {
		return 0, "", false
	}
	path, ok := op[1].([]any)
	if !ok || len(path) != 4 || path[0] != "streaming" || path[1] != "blocks" || path[3] != "text" {
		return 0, "", false
	}
	suffix, ok := op[2].(string)
	if !ok {
		return 0, "", false
	}
	idx, ok := asUint(path[2])
	return idx, suffix, ok
}

func decodeProperty[T any](obj map[string]any, key string, dst *T) error {
	v, exists := obj[key]
	var value T
	if exists {
		if err := schemaCheck(stateProperty+key, v); err != nil {
			return err
		}
		var err error
		value, err = decode[T](v)
		if err != nil {
			return err
		}
	}
	// Absent optional properties have the zero value, as in a fresh decode.
	*dst = value
	return nil
}

func windowMembershipOp(code string, path []any) bool {
	if len(path) < 2 {
		return false
	}
	switch path[1] {
	case "entries":
		return len(path) == 2 && code == "p" || len(path) <= 3 && oneOf(code, "s", "d")
	case "beforeEntryId", "lastEntryId":
		return len(path) == 2 && oneOf(code, "s", "d")
	}
	return false
}

func decodeWindow(before, after any, prev TranscriptWindow) (TranscriptWindow, map[string]any, error) {
	var w TranscriptWindow
	obj, ok := after.(map[string]any)
	if !ok || len(obj) != 3 || !keys(obj, "beforeEntryId", "lastEntryId", "entries") {
		return w, nil, ErrProtocol
	}
	entries, ok := obj["entries"].([]any)
	if !ok || len(entries) > 100 { // state.window.entries maxItems
		return w, nil, ErrProtocol
	}
	old, ok := before.(map[string]any)
	if !ok {
		return w, nil, ErrProtocol
	}
	oldEntries, ok := old["entries"].([]any)
	if !ok || len(oldEntries) != len(prev.Entries) {
		return w, nil, ErrProtocol
	}
	if err := decodeWindowID(obj, "beforeEntryId", &w.BeforeEntryID); err != nil {
		return w, nil, err
	}
	if err := decodeWindowID(obj, "lastEntryId", &w.LastEntryID); err != nil {
		return w, nil, err
	}

	// The preceding window is the bounded cache. Only reuse a typed entry
	// when its canonical content matches; an ID alone proves nothing about
	// replacements.
	cached := make(map[ID]int, len(oldEntries))
	for i, entry := range prev.Entries {
		cached[entry.ID] = i
	}
	w.Entries = make([]Entry, len(entries))
	compacted := make([]any, len(entries))
	for i, raw := range entries {
		if ce, ok := raw.(*compactEntry); ok {
			if j, found := cached[ce.id]; found && oldEntries[j] == ce {
				w.Entries[i] = prev.Entries[j]
				compacted[i] = ce
				continue
			}
			return w, nil, ErrProtocol
		}
		m, _ := raw.(map[string]any)
		id, _ := m["id"].(string)
		h := entryDigest(raw)
		if j, found := cached[ID(id)]; found {
			if oldCE, ok := oldEntries[j].(*compactEntry); ok && oldCE.hash == h {
				w.Entries[i] = prev.Entries[j]
				compacted[i] = oldCE
				continue
			}
		}
		if err := schemaCheck("entry", raw); err != nil {
			return w, nil, err
		}
		entry, err := decode[Entry](raw)
		if err != nil {
			return w, nil, err
		}
		w.Entries[i] = entry
		compacted[i] = &compactEntry{id: entry.ID, hash: h, emptyErrors: explicitEmptyErrorIndices(raw)}
	}
	if !validWindow(w) {
		return w, nil, ErrProtocol
	}
	outWindow := maps.Clone(obj)
	outWindow["entries"] = compacted
	return w, outWindow, nil
}

func decodeWindowID(obj map[string]any, key string, dst **ID) error {
	v := obj[key]
	if err := schemaCheck(stateProperty+"window/properties/"+key, v); err != nil {
		return err
	}
	id, err := decode[*ID](v)
	*dst = id
	return err
}

func applyOps(before map[string]any, ops []any) (map[string]any, error) {
	// edit copies only the containers it writes, including when they came
	// from an earlier op's argument. Published trees are never edited in place.
	var root any = before
	for index, raw := range ops {
		op, ok := raw.([]any)
		if !ok || len(op) < 2 {
			return nil, ErrProtocol
		}
		code, ok := op[0].(string)
		if !ok {
			return nil, ErrProtocol
		}
		if code == "r" {
			if index != 0 || len(op) != 2 {
				return nil, ErrProtocol
			}
			if _, ok := op[1].(map[string]any); !ok {
				return nil, ErrProtocol
			}
			root = op[1]
			continue
		}
		path, ok := op[1].([]any)
		if !ok || len(path) < 1 || len(path) > 32 {
			return nil, ErrProtocol
		}
		var err error
		root, err = edit(root, path, code, op[2:])
		if err != nil {
			return nil, err
		}
	}
	return root.(map[string]any), nil
}

func edit(parent any, path []any, code string, args []any) (any, error) {
	var target any
	var exists bool
	var set func(any) any
	var remove func() any
	if key, ok := path[0].(string); ok {
		obj, ok := parent.(map[string]any)
		if !ok || oneOf(key, "__proto__", "constructor", "prototype") {
			return nil, ErrProtocol
		}
		target, exists = obj[key]
		set = func(v any) any {
			out := maps.Clone(obj)
			out[key] = v
			return out
		}
		remove = func() any {
			out := maps.Clone(obj)
			delete(out, key)
			return out
		}
	} else {
		at, ok := asUint(path[0])
		arr, isArray := parent.([]any)
		if !ok || !isArray || at > uint64(len(arr)) {
			return nil, ErrProtocol
		}
		n := int(at)
		exists = n < len(arr)
		if exists {
			target = arr[n]
		}
		set = func(v any) any {
			if exists {
				out := slices.Clone(arr)
				out[n] = v
				return out
			}
			return append(arr[:n:n], v)
		}
		if exists {
			remove = func() any { return slices.Delete(slices.Clone(arr), n, n+1) }
		}
	}

	if len(path) > 1 {
		if !exists {
			return nil, ErrProtocol
		}
		next, err := edit(target, path[1:], code, args)
		if err != nil {
			return nil, err
		}
		return set(next), nil
	}
	if code == "s" && len(args) == 1 {
		return set(args[0]), nil
	}
	if code == "d" && len(args) == 0 && remove != nil {
		return remove(), nil
	}
	if !exists {
		return nil, ErrProtocol
	}
	switch code {
	case "a":
		if len(args) != 1 {
			break
		}
		suffix, ok := args[0].(string)
		if !ok {
			break
		}
		switch s := target.(type) {
		case string:
			return set(s + suffix), nil
		case splitUTF16:
			return set(append(s[:len(s):len(s)], utf16.Encode([]rune(suffix))...)), nil
		}
	case "t":
		if len(args) != 1 {
			break
		}
		count, ok := asUint(args[0])
		if !ok {
			break
		}
		var units []uint16
		switch s := target.(type) {
		case string:
			units = utf16.Encode([]rune(s))
		case splitUTF16:
			units = s
		default:
			return nil, ErrProtocol
		}
		kept := units[min(count, uint64(len(units))):]
		if len(kept) > 0 && kept[0] >= 0xdc00 && kept[0] <= 0xdfff {
			return set(splitUTF16(kept)), nil
		}
		return set(string(utf16.Decode(kept))), nil
	case "p":
		arr, ok := target.([]any)
		if !ok || len(args) != 3 {
			break
		}
		index, indexOK := asUint(args[0])
		n, nOK := asUint(args[1])
		insert, insertOK := args[2].([]any)
		if !indexOK || !nOK || !insertOK {
			break
		}
		from := int(min(index, uint64(len(arr))))
		to := from + int(min(n, uint64(len(arr)-from)))
		out := make([]any, from+len(insert)+len(arr)-to)
		copy(out, arr[:from])
		copy(out[from:], insert)
		copy(out[from+len(insert):], arr[to:])
		return set(out), nil
	case "m":
		arr, ok := target.([]any)
		if !ok || len(args) != 1 {
			break
		}
		order, ok := args[0].([]any)
		if !ok || len(order) != len(arr) {
			break
		}
		out := make([]any, len(arr))
		seen := make([]bool, len(arr))
		for i, p := range order {
			index, ok := asUint(p)
			if !ok || index >= uint64(len(arr)) || seen[index] {
				return nil, ErrProtocol
			}
			seen[index], out[i] = true, arr[index]
		}
		return set(out), nil
	}
	return nil, ErrProtocol
}

type splitUTF16 []uint16

func (splitUTF16) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("trim splits a surrogate pair")
}
