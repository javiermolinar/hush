package sdk

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:generate go run ./internal/copy-schema
//go:embed internal/core.schema.json
var coreSchema []byte

//go:embed internal/hello.schema.json
var helloSchema []byte

//go:embed internal/intro.schema.json
var introSchema []byte

//go:embed internal/thread-directory.schema.json
var threadDirectorySchema []byte

//go:embed internal/images.schema.json
var imagesSchema []byte

const stateProperty = "state/properties/"

// An attach that only uses native hello (such as hush status) should not
// compile validators for negotiated features. Compile each
// group once on first use and share the immutable validators across clients.
var imagesWire = lazySchema(imagesSchema, "urn:hush:protocol:images:1", "successEnvelope")
var threadDirectoryWire = lazySchema(threadDirectorySchema, "urn:hush:protocol:thread-directory:1", "successEnvelope", "successEnvelopeV2", "successWorkspace", "successWorkspaceSearch")
var intros = lazySchema(introSchema, "urn:hush:protocol:intro:1", "successEnvelope", "successEnvelopeV2")
var helloWire = lazySchema(helloSchema, "urn:hush:protocol:core:1", "request", "success")
var wireSchema = lazySchema(coreSchema, "urn:hush:protocol:core:1",
	"request", "success", "failureReply", "state", "stateEnd", "patch", "entry", "text", "thinkingBlock",
	stateProperty+"thread", stateProperty+"agent", stateProperty+"usage",
	stateProperty+"tools", stateProperty+"queue", stateProperty+"compactions",
	stateProperty+"compactionFailure", stateProperty+"run", stateProperty+"failure", stateProperty+"streaming",
	stateProperty+"window/properties/beforeEntryId", stateProperty+"window/properties/lastEntryId",
)

func lazySchema(data []byte, url string, keys ...string) func() map[string]*jsonschema.Schema {
	return sync.OnceValue(func() map[string]*jsonschema.Schema { return loadSchema(data, url, keys...) })
}

type methodPattern struct {
	expr  string
	match func(string) bool
}

func (p *methodPattern) String() string            { return p.expr }
func (p *methodPattern) MatchString(s string) bool { return p.match(s) }

var schemaPatterns = [...]jsonschema.Regexp{
	wireToken, directoryCursor,
	&methodPattern{`^[A-Za-z][A-Za-z0-9_-]{0,63}$`, validExtSegment},
	&methodPattern{`^ext\.[A-Za-z][A-Za-z0-9_-]{0,63}\.[A-Za-z][A-Za-z0-9_-]{0,63}$`, isExtensionMethod},
}

// Go expands counted repetitions into large regexp programs. Reuse the SDK
// checks for exact matches in our embedded schemas, including during schema
// compilation. A changed pattern falls back to the library's default engine.
func schemaRegexp(pattern string) (jsonschema.Regexp, error) {
	for _, p := range schemaPatterns {
		if pattern == p.String() {
			return p, nil
		}
	}
	return regexp.Compile(pattern)
}

func loadSchema(data []byte, url string, keys ...string) map[string]*jsonschema.Schema {
	c := jsonschema.NewCompiler()
	c.UseRegexpEngine(schemaRegexp)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	if err := c.AddResource(url, doc); err != nil {
		panic(err)
	}
	result := make(map[string]*jsonschema.Schema)
	for _, key := range keys {
		result[key], err = c.Compile(url + "#/$defs/" + key)
		if err != nil {
			panic(err)
		}
	}
	return result
}

func schemaCheck(name string, value any) error {
	schemas := wireSchema
	if name == "request" || name == "success" {
		if frame, ok := value.(map[string]any); ok && frame["method"] == "hello" {
			schemas = helloWire
		}
	}
	if err := schemas()[name].Validate(value); err != nil {
		return fmt.Errorf("%w: schema %s", ErrProtocol, name)
	}
	return nil
}

func decodeState(tree map[string]any, expected ID) (State, error) {
	if err := schemaCheck("state", tree); err != nil {
		return State{}, err
	}
	s, err := decode[State](tree)
	if err != nil {
		return State{}, err
	}
	if s.Thread.ID != expected || !validWindow(s.Window) {
		return State{}, ErrProtocol
	}
	return s, nil
}

func validWindow(w TranscriptWindow) bool {
	n := len(w.Entries)
	if n == 0 {
		return w.BeforeEntryID == nil && w.LastEntryID == nil
	}
	return ordered(w.Entries) && w.LastEntryID != nil && *w.LastEntryID == w.Entries[n-1].ID &&
		(w.BeforeEntryID == nil || cmpID(*w.BeforeEntryID, w.Entries[0].ID) < 0)
}

func ordered(entries []Entry) bool {
	for i, entry := range entries {
		if !entry.ID.Valid() || i > 0 && cmpID(entries[i-1].ID, entry.ID) >= 0 {
			return false
		}
	}
	return true
}
