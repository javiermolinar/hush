package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type answer struct {
	value any
	err   error
}

type pendingCall struct {
	method string
	reply  func(any) error
	reject func(*ServerError) error
	done   chan answer
}

type session struct {
	wire net.Conn
	done chan struct{}
	gate chan struct{} // serializes writes and deadline changes

	mu          sync.Mutex
	cause       error
	next        uint64
	pending     map[string]pendingCall
	pane        *paneSession      // guarded by mu; only present on the interactive command connection
	paneBackend *localPaneBackend // guarded by mu; socket/epoch evidence, independent of the route
	paneGate    chan struct{}     // serializes native probe, revocation, and v2 downgrade

	hello    Hello // set before publishing the session
	verified bool  // guarded by mu; events are forbidden during the handshake
	event    func(map[string]any) error
	rawEvent func([]byte) (bool, error)
}

func (c *Client) dial(ctx, lifetime context.Context, offered map[string][]uint64, event func(map[string]any) error) (*session, error) {
	return c.dialWithRaw(ctx, lifetime, offered, event, nil)
}

func (c *Client) dialWithRaw(ctx, lifetime context.Context, offered map[string][]uint64, event func(map[string]any) error, rawEvent func([]byte) (bool, error)) (_ *session, err error) {
	if c.life.Err() != nil {
		return nil, ErrClosed
	}
	if c.changedStore() {
		return nil, ErrStoreChanged
	}
	dialCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lifetime, cancel)
	defer func() { stop(); cancel() }()
	var conn net.Conn
	if c.dialUnix == nil {
		conn, err = (&net.Dialer{}).DialContext(dialCtx, "unix", c.path)
	} else {
		conn, err = c.dialUnix(dialCtx, c.path)
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, &TransportError{Err: err}
	}
	if conn == nil {
		return nil, ErrProtocol
	}
	s := &session{wire: conn, done: make(chan struct{}), gate: make(chan struct{}, 1),
		paneGate: make(chan struct{}, 1), pending: make(map[string]pendingCall), event: event, rawEvent: rawEvent}
	release := context.AfterFunc(lifetime, func() { s.fail(ErrClosed) })
	go func() { s.read(); release(); c.untrack(s) }()
	defer func() {
		if err != nil {
			s.fail(err)
			var loss *TransportError
			if errors.As(err, &loss) {
				err = &TransportError{Err: loss.Err} // only read-only negotiation was sent
			}
		}
	}()
	offer := make(map[string][]uint64, len(offered)+len(c.required)+1)
	maps.Copy(offer, offered)
	for name, version := range c.required {
		offer[name] = []uint64{version}
	}
	offer[storeIdentityCap] = []uint64{StoreIdentityVersion}
	p := struct {
		Versions     []int               `json:"versions"`
		Capabilities map[string][]uint64 `json:"capabilities,omitempty"`
	}{[]int{1}, offer}
	v, err := s.call(dialCtx, "hello", p, func(v any) error {
		h, err := decode[Hello](v)
		if err != nil {
			return err
		}
		for name, version := range h.Capabilities {
			found := false
			for _, candidate := range offer[name] {
				found = found || version == candidate
			}
			if !found {
				return ErrProtocol
			}
		}
		s.mu.Lock()
		s.hello = h
		s.mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	h := s.hello
	proof := storeProof{epoch: h.Epoch}
	if h.Capabilities[storeIdentityCap] == StoreIdentityVersion {
		v, err = s.call(dialCtx, storeIdentityGet, nil, nil)
		if err != nil {
			return nil, err
		}
		id, err := parseStoreIdentity(v)
		if err != nil {
			return nil, err
		}
		proof = storeProof{identity: id}
	}
	if err := c.verifyStore(dialCtx, lifetime, s, h, proof); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *session) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cause != nil {
		return
	}
	s.cause = err
	if s.pane != nil {
		s.pane.cancel()
	}
	close(s.done)
	_ = s.wire.Close()
}

func (s *session) lost(indeterminate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &TransportError{Err: s.cause, Indeterminate: indeterminate}
}

func (s *session) read() {
	r := bufio.NewReaderSize(s.wire, 32*1024)
	for {
		data, err := readRecord(r)
		if err != nil {
			s.fail(err)
			return
		}
		if s.rawEvent != nil {
			s.mu.Lock()
			verified := s.verified
			s.mu.Unlock()
			if verified {
				handled, err := s.rawEvent(data)
				if err != nil {
					s.fail(err)
					return
				}
				if handled {
					continue
				}
			}
		}
		v, err := parseJSON(data)
		if err == nil {
			if f, ok := v.(map[string]any); ok {
				err = s.receive(f)
			} else {
				err = ErrProtocol
			}
		}
		if err != nil {
			s.fail(err)
			return
		}
	}
}

func (s *session) receive(f map[string]any) error {
	typ, _ := f["type"].(string)
	if typ == "pane_call" {
		return s.receivePaneCall(f)
	}
	if typ == "pane_cancel" {
		return s.receivePaneCancel(f)
	}
	if typ == "patch" || typ == "state_end" {
		s.mu.Lock()
		verified := s.verified
		s.mu.Unlock()
		if !verified || s.event == nil {
			return ErrProtocol
		}
		return s.event(f)
	}
	if typ != "response" {
		return ErrProtocol
	}
	ok, present := f["ok"].(bool)
	if !present {
		return ErrProtocol
	}
	schema := "failureReply"
	if ok {
		schema = "success"
	}
	method, _ := f["method"].(string)
	storeReply := strings.HasPrefix(method, "ext.storeIdentity.")
	if storeReply {
		s.mu.Lock()
		version := s.hello.Capabilities[storeIdentityCap]
		s.mu.Unlock()
		if err := storeEnvelope(f, method, version, ok); err != nil {
			return err
		}
	} else if ok && (method == introGet || method == introRename || method == introRetry || method == introDismiss) {
		s.mu.Lock()
		version := s.hello.Capabilities["intro"]
		s.mu.Unlock()
		key := "successEnvelope"
		if version == IntroActionsVersion {
			key = "successEnvelopeV2"
		}
		if err := intros()[key].Validate(f); err != nil {
			return fmt.Errorf("%w: intro schema", ErrProtocol)
		}
	} else if ok && (method == threadDirectoryList || method == threadDirectoryGet || method == threadDirectoryNew || method == threadDirectoryArchive) {
		s.mu.Lock()
		version, workspace := s.hello.Capabilities["threadDirectory"], s.hello.Capabilities["threadWorkspace"]
		s.mu.Unlock()
		key := "successEnvelope"
		if version == ThreadManagementVersion {
			key = "successEnvelopeV2"
			if method == threadDirectoryList {
				switch workspace {
				case ThreadWorkspaceSearchVersion:
					key = "successWorkspaceSearch"
				case ThreadWorkspaceVersion:
					if result, ok := f["result"].(map[string]any); ok {
						if _, hasScope := result["workspaceMatches"]; hasScope {
							key = "successWorkspace"
						}
					}
				}
			}
		} else if version != ThreadDirectoryVersion || method != threadDirectoryList {
			return fmt.Errorf("%w: thread directory negotiation", ErrProtocol)
		}
		if err := threadDirectoryWire()[key].Validate(f); err != nil {
			return fmt.Errorf("%w: thread directory schema", ErrProtocol)
		}
	} else if ok && (method == imageSubmit || method == imageGet) {
		s.mu.Lock()
		version := s.hello.Capabilities["images"]
		s.mu.Unlock()
		if version != ImagesVersion || imagesWire()["successEnvelope"].Validate(f) != nil {
			return fmt.Errorf("%w: images schema or negotiation", ErrProtocol)
		}
	} else if ok && slices.Contains(planMethods, method) {
		s.mu.Lock()
		version := s.hello.Capabilities[planCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, PlanVersion); err != nil {
			return err
		}
	} else if ok && method == subagentOverview {
		s.mu.Lock()
		version := s.hello.Capabilities[subagentsCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, SubagentOverviewVersion); err != nil {
			return err
		}
	} else if ok && method == loadedContextGet {
		s.mu.Lock()
		version := s.hello.Capabilities[loadedContextCapability]
		s.mu.Unlock()
		if version != LoadedContextVersion && version != LoadedContextAgentsVersion {
			return ErrProtocol
		}
		if err := optionalEnvelope(f, version, version); err != nil {
			return err
		}
	} else if ok && (method == workspaceSkillsList || method == workspaceSkillsSubmit) {
		s.mu.Lock()
		version := s.hello.Capabilities[workspaceSkillsCapability]
		s.mu.Unlock()
		if !supportedWorkspaceSkills(version) {
			return ErrProtocol
		}
		if err := optionalEnvelope(f, version, version); err != nil {
			return err
		}
		if method == workspaceSkillsSubmit {
			if err := schemaCheck("success", map[string]any{
				"type": f["type"], "id": f["id"], "method": "submit", "ok": true, "result": f["result"],
			}); err != nil {
				return err
			}
		}
	} else if ok && (method == paneBind || method == paneResult || method == paneUnbind || method == paneWorkspace) {
		s.mu.Lock()
		version := s.hello.Capabilities[paneControlCap]
		s.mu.Unlock()
		if !supportedPaneControl(version) {
			return ErrProtocol
		}
		if err := optionalEnvelope(f, version, version); err != nil {
			return err
		}
	} else if ok && (method == environmentSubmit || method == paneSubmit) {
		capability, expected := clientEnvironmentCapability, uint64(ClientEnvironmentVersion)
		if method == paneSubmit {
			capability = paneControlCap
		}
		s.mu.Lock()
		version := s.hello.Capabilities[capability]
		s.mu.Unlock()
		if method == paneSubmit {
			if !supportedPaneControl(version) {
				return ErrProtocol
			}
			expected = version
		}
		if err := optionalEnvelope(f, version, expected); err != nil {
			return err
		}
		// Both extensions return the exact core submit receipt under their own method.
		if err := schemaCheck("success", map[string]any{
			"type": f["type"], "id": f["id"], "method": "submit", "ok": true, "result": f["result"],
		}); err != nil {
			return err
		}
	} else if ok && (method == gitDiffWaitMethod || method == workspaceScopeWaitMethod) {
		capability, expected := gitDiffWatchCapability, uint64(GitDiffWatchVersion)
		if method == workspaceScopeWaitMethod {
			capability, expected = workspaceScopeWatchCapability, WorkspaceScopeWatchVersion
		}
		s.mu.Lock()
		version := s.hello.Capabilities[capability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, expected); err != nil {
			return err
		}
	} else if ok && (method == workspaceFilesPrefix+"scope" || method == workspaceFilesPrefix+"list" || method == workspaceFileSearchMethod) {
		s.mu.Lock()
		version := s.hello.Capabilities[workspaceFilesCapability]
		s.mu.Unlock()
		if version != WorkspaceFileProjectPathsVersion && version != WorkspaceFileSearchVersion &&
			(version != WorkspaceFilesVersion || method == workspaceFileSearchMethod) {
			return ErrProtocol
		}
		if err := optionalEnvelope(f, version, version); err != nil {
			return err
		}
	} else if ok && (method == gitDiffPrefix+"summary" || method == gitDiffPrefix+"file") {
		s.mu.Lock()
		version := s.hello.Capabilities[gitDiffCapability]
		s.mu.Unlock()
		if version != GitDiffVersion && version != GitDiffLaunchVersion {
			return ErrProtocol
		}
		if err := optionalEnvelope(f, version, version); err != nil {
			return err
		}
	} else if ok && strings.HasPrefix(method, checkpointPrefix) {
		s.mu.Lock()
		version := s.hello.Capabilities[checkpointCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, CheckpointsVersion); err != nil {
			return err
		}
	} else if ok && strings.HasPrefix(method, schedulesPrefix) {
		s.mu.Lock()
		version := s.hello.Capabilities[schedulesCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, SchedulesVersion); err != nil {
			return err
		}
	} else if ok && (method == settingsGetMethod || method == settingsSetMethod) {
		s.mu.Lock()
		version := s.hello.Capabilities[settingsCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, SettingsVersion); err != nil {
			return err
		}
	} else if ok && strings.HasPrefix(method, metricsPrefix) {
		s.mu.Lock()
		version := s.hello.Capabilities[metricsCapability]
		s.mu.Unlock()
		if err := optionalEnvelope(f, version, MetricsVersion); err != nil {
			return err
		}
	} else if ok && method == runtimeStopMethod {
		s.mu.Lock()
		version := s.hello.Capabilities[runtimeCapability]
		s.mu.Unlock()
		if version != RuntimeVersion || len(f) != 5 || !keys(f, "type", "id", "method", "ok", "result") {
			return fmt.Errorf("%w: runtime stop envelope or negotiation", ErrProtocol)
		}
		if id, ok := f["id"].(string); !ok || !token(id) {
			return ErrProtocol
		}
		if result, ok := f["result"].(map[string]any); !ok || len(result) != 0 {
			return fmt.Errorf("%w: runtime stop result", ErrProtocol)
		}
	} else if ok && method == nativeStopMethod {
		s.mu.Lock()
		version := s.hello.Capabilities["nativeStop"]
		s.mu.Unlock()
		if version != NativeStopVersion || len(f) != 5 || !keys(f, "type", "id", "method", "ok", "result") {
			return fmt.Errorf("%w: native stop envelope or negotiation", ErrProtocol)
		}
		if id, ok := f["id"].(string); !ok || !token(id) {
			return ErrProtocol
		}
	} else if ok && (method == modelCatalogList || method == modelCatalogNew) {
		s.mu.Lock()
		version := s.hello.Capabilities[modelCatalogCapability]
		s.mu.Unlock()
		if !validModelCatalogVersion(version) || method == modelCatalogNew && version != ModelCatalogDraftVersion ||
			len(f) != 5 || !keys(f, "type", "id", "method", "ok", "result") {
			return fmt.Errorf("%w: model catalog envelope or negotiation", ErrProtocol)
		}
		if id, ok := f["id"].(string); !ok || !token(id) {
			return ErrProtocol
		}
		if method == modelCatalogNew {
			// Creation returns the core thread.new result under its own method.
			if err := schemaCheck("success", map[string]any{
				"type": f["type"], "id": f["id"], "method": "thread.new", "ok": true, "result": f["result"],
			}); err != nil {
				return err
			}
		}
	} else if err := schemaCheck(schema, f); err != nil {
		return err
	}
	id := f["id"].(string)
	s.mu.Lock()
	call, pending := s.pending[id]
	issued := s.next
	if pending {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	if !pending {
		if storeReply {
			return ErrProtocol
		}
		// A caller can cancel a wait without cancelling admitted work.
		n, err := strconv.ParseUint(id, 10, 64)
		if err != nil || n == 0 || n > issued || strconv.FormatUint(n, 10) != id {
			return ErrProtocol
		}
		return nil
	}
	if f["method"] != call.method {
		return ErrProtocol
	}
	if !ok {
		out, err := decode[ServerError](f["error"])
		if err != nil {
			return err
		}
		if call.reject != nil {
			if err := call.reject(&out); err != nil {
				return err
			}
		}
		call.done <- answer{err: &out}
		return nil
	}
	v := f["result"]
	if call.reply != nil {
		if err := call.reply(v); err != nil {
			return err
		}
	}
	call.done <- answer{value: v}
	return nil
}

func isExtensionMethod(method string) bool {
	rest, ok := strings.CutPrefix(method, "ext.")
	if !ok {
		return false
	}
	ns, op, ok := strings.Cut(rest, ".")
	if !ok || strings.ContainsRune(op, '.') {
		return false
	}
	return validExtSegment(ns) && validExtSegment(op)
}

func validExtSegment(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	c0 := s[0]
	if !(c0 >= 'A' && c0 <= 'Z' || c0 >= 'a' && c0 <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (s *session) send(ctx context.Context, method string, params any, receive func(any) error, reject func(*ServerError) error) (uint64, chan answer, error) {
	var paramBytes []byte
	var p any
	if params == nil {
		paramBytes = []byte("{}")
		p = map[string]any{}
	} else {
		var err error
		paramBytes, err = json.Marshal(params)
		if err != nil {
			return 0, nil, err
		}
		if err := validateJSONObject(paramBytes); err != nil {
			return 0, nil, err
		}
		if !isExtensionMethod(method) {
			var ok bool
			if p, ok = toSchemaValue(params); !ok {
				p, err = parseJSON(paramBytes)
				if err != nil {
					return 0, nil, err
				}
			}
		}
	}
	select {
	case s.gate <- struct{}{}:
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case <-s.done:
		return 0, nil, s.lost(false)
	}
	defer func() { <-s.gate }()
	return s.write(ctx, method, paramBytes, p, receive, reject)
}

func (s *session) call(ctx context.Context, method string, params any, receive func(any) error) (any, error) {
	n, waiter, err := s.send(ctx, method, params, receive, nil)
	if err != nil {
		return nil, err
	}
	return s.await(ctx, n, waiter)
}

func (s *session) await(ctx context.Context, n uint64, waiter chan answer) (any, error) {
	id := strconv.FormatUint(n, 10)
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	select {
	case out := <-waiter:
		return out.value, out.err
	case <-ctx.Done():
		select {
		case out := <-waiter:
			return out.value, out.err
		default:
		}
		return nil, &TransportError{Err: ctx.Err(), Indeterminate: true}
	case <-s.done:
		select {
		case out := <-waiter:
			return out.value, out.err
		default:
		}
		return nil, s.lost(true)
	}
}

func (s *session) write(ctx context.Context, method string, paramBytes []byte, p any, receive func(any) error, reject func(*ServerError) error) (uint64, chan answer, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	if s.cause != nil {
		err := s.cause
		s.mu.Unlock()
		return 0, nil, &TransportError{Err: err}
	}
	n := s.next + 1
	s.mu.Unlock()
	id := strconv.FormatUint(n, 10)
	if !isExtensionMethod(method) {
		f := map[string]any{"type": "request", "id": id, "method": method, "params": p}
		if err := schemaCheck("request", f); err != nil {
			return 0, nil, err
		}
	}
	frame := make([]byte, 0, len(paramBytes)+len(id)+len(method)+52)
	frame = append(frame, `{"type":"request","id":`...)
	frame = appendJSONString(frame, id)
	frame = append(frame, `,"method":`...)
	frame = appendJSONString(frame, method)
	frame = append(frame, `,"params":`...)
	frame = append(frame, paramBytes...)
	frame = append(frame, '}')
	if len(frame) > MaxRecord {
		return 0, nil, fmt.Errorf("%w: record too large", ErrProtocol)
	}
	frame = append(frame, '\n')
	waiter := make(chan answer, 1)
	s.mu.Lock()
	s.next, s.pending[id] = n, pendingCall{method: method, done: waiter, reply: receive, reject: reject}
	s.mu.Unlock()

	// SetWriteDeadline and its cancellation callback are serialized with every other writer.
	if at, ok := ctx.Deadline(); ok {
		_ = s.wire.SetWriteDeadline(at)
	}
	signalled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = s.wire.SetWriteDeadline(time.Now()); close(signalled) })
	written, err := s.wire.Write(frame)
	if !stop() {
		<-signalled
	}
	_ = s.wire.SetWriteDeadline(time.Time{})
	if err == nil && written != len(frame) {
		err = io.ErrShortWrite
	}
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			err = cause
		}
		s.fail(err)
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		return 0, nil, &TransportError{Err: err, Indeterminate: written > 0}
	}
	return n, waiter, nil
}

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		dst = append(dst, s[start:i]...)
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
		start = i + 1
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}
