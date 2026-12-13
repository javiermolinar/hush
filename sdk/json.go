package sdk

import (
	"bufio"
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

func readRecord(r *bufio.Reader) ([]byte, error) {
	var frame []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(frame)+len(part) > MaxRecord+2 {
			return nil, fmt.Errorf("%w: record too large", ErrProtocol)
		}
		if err == bufio.ErrBufferFull {
			frame = append(frame, part...)
			continue
		}
		if err != nil {
			if err == io.EOF && len(frame)+len(part) != 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if frame == nil {
			frame = part
		} else {
			frame = append(frame, part...)
		}
		frame = bytes.TrimSuffix(bytes.TrimSuffix(frame, []byte("\n")), []byte("\r"))
		if len(frame) > MaxRecord {
			return nil, fmt.Errorf("%w: record too large", ErrProtocol)
		}
		return frame, nil
	}
}

// encoding/json replaces invalid Unicode and accepts repeated keys by default; the wire does not.
func parseJSON(data []byte) (any, error) {
	if !utf8.Valid(data) || !escapedUTF16(data) {
		return nil, ErrProtocol
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := readValue(d, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProtocol, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrProtocol
	}
	return v, nil
}

func parseHex4(b []byte) (uint16, bool) {
	var v uint16
	for i := range 4 {
		c := b[i]
		var d uint16
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = v<<4 | d
	}
	return v, true
}

func escapedUTF16(data []byte) bool {
	for i := 0; i+1 < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		if i+4 >= len(data) {
			return false
		}
		code, ok := parseHex4(data[i+1 : i+5])
		if !ok {
			return false
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code >= 0xd800 && code < 0xdc00 {
			if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return false
			}
			tail, ok := parseHex4(data[i+3 : i+7])
			if !ok || tail < 0xdc00 || tail > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func readValue(d *json.Decoder, depth int) (any, error) {
	if depth > 256 {
		return nil, fmt.Errorf("JSON nesting limit")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		out := make(map[string]any)
		for d.More() {
			t, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := t.(string)
			if !ok {
				return nil, ErrProtocol
			}
			if _, found := out[key]; found {
				return nil, fmt.Errorf("duplicate object key")
			}
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		_, err := d.Token()
		return out, err
	case json.Delim('['):
		out := make([]any, 0)
		for d.More() {
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := d.Token()
		return out, err
	case json.Delim('}'), json.Delim(']'):
		return nil, ErrProtocol
	default:
		if n, ok := t.(json.Number); ok {
			f, err := n.Float64()
			if err != nil || math.IsInf(f, 0) {
				return nil, fmt.Errorf("nonfinite number")
			}
			// Wire numbers have JavaScript semantics; bound exponent and decimal work in validation.
			if math.Abs(f) <= maxSafe && f == math.Trunc(f) {
				return json.Number(strconv.FormatInt(int64(f), 10)), nil
			}
			return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
		}
		return t, nil
	}
}

// validateJSONObject validates that data is a single strict JSON object: valid UTF-8,
// valid UTF-16 escapes, no duplicate keys, finite numbers, depth <= 256, and no trailing data.
func validateJSONObject(data []byte) error {
	if !utf8.Valid(data) || !escapedUTF16(data) {
		return ErrProtocol
	}
	s := jsonScanner{b: data}
	s.skipWS()
	if s.pos >= len(s.b) || s.b[s.pos] != '{' {
		return ErrProtocol
	}
	if err := s.scanObject(0); err != nil {
		return err
	}
	s.skipWS()
	if s.pos != len(s.b) {
		return ErrProtocol
	}
	return nil
}

type jsonScanner struct {
	b   []byte
	pos int
}

func (s *jsonScanner) skipWS() {
	for s.pos < len(s.b) {
		switch s.b[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func (s *jsonScanner) scanValue(depth int) error {
	if depth > 256 {
		return fmt.Errorf("%w: JSON nesting limit", ErrProtocol)
	}
	s.skipWS()
	if s.pos >= len(s.b) {
		return ErrProtocol
	}
	switch s.b[s.pos] {
	case '{':
		return s.scanObject(depth)
	case '[':
		return s.scanArray(depth)
	case '"':
		_, _, err := s.scanString()
		return err
	case 't':
		if s.pos+4 <= len(s.b) && string(s.b[s.pos:s.pos+4]) == "true" {
			s.pos += 4
			return nil
		}
		return ErrProtocol
	case 'f':
		if s.pos+5 <= len(s.b) && string(s.b[s.pos:s.pos+5]) == "false" {
			s.pos += 5
			return nil
		}
		return ErrProtocol
	case 'n':
		if s.pos+4 <= len(s.b) && string(s.b[s.pos:s.pos+4]) == "null" {
			s.pos += 4
			return nil
		}
		return ErrProtocol
	default:
		return s.scanNumber()
	}
}

func (s *jsonScanner) scanObject(depth int) error {
	if depth > 256 {
		return fmt.Errorf("%w: JSON nesting limit", ErrProtocol)
	}
	s.pos++ // skip '{'
	s.skipWS()
	if s.pos < len(s.b) && s.b[s.pos] == '}' {
		s.pos++
		return nil
	}
	var small [8][]byte
	smallN := 0
	var large map[string]struct{}
	for {
		s.skipWS()
		if s.pos >= len(s.b) || s.b[s.pos] != '"' {
			return ErrProtocol
		}
		raw, escaped, err := s.scanString()
		if err != nil {
			return err
		}
		var keyBytes []byte
		if escaped {
			var decoded string
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return ErrProtocol
			}
			keyBytes = []byte(decoded)
		} else {
			keyBytes = raw[1 : len(raw)-1]
		}
		if large != nil {
			if _, dup := large[string(keyBytes)]; dup {
				return fmt.Errorf("%w: duplicate object key", ErrProtocol)
			}
			large[string(keyBytes)] = struct{}{}
		} else {
			for i := range smallN {
				if bytes.Equal(small[i], keyBytes) {
					return fmt.Errorf("%w: duplicate object key", ErrProtocol)
				}
			}
			if smallN < len(small) {
				small[smallN] = keyBytes
				smallN++
			} else {
				large = make(map[string]struct{}, 16)
				for i := range smallN {
					large[string(small[i])] = struct{}{}
				}
				large[string(keyBytes)] = struct{}{}
			}
		}
		s.skipWS()
		if s.pos >= len(s.b) || s.b[s.pos] != ':' {
			return ErrProtocol
		}
		s.pos++
		if err := s.scanValue(depth + 1); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.b) {
			return ErrProtocol
		}
		if s.b[s.pos] == '}' {
			s.pos++
			return nil
		}
		if s.b[s.pos] != ',' {
			return ErrProtocol
		}
		s.pos++
	}
}

func (s *jsonScanner) scanArray(depth int) error {
	if depth > 256 {
		return fmt.Errorf("%w: JSON nesting limit", ErrProtocol)
	}
	s.pos++ // skip '['
	s.skipWS()
	if s.pos < len(s.b) && s.b[s.pos] == ']' {
		s.pos++
		return nil
	}
	for {
		if err := s.scanValue(depth + 1); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.b) {
			return ErrProtocol
		}
		if s.b[s.pos] == ']' {
			s.pos++
			return nil
		}
		if s.b[s.pos] != ',' {
			return ErrProtocol
		}
		s.pos++
	}
}

func (s *jsonScanner) scanString() (raw []byte, escaped bool, err error) {
	start := s.pos
	s.pos++ // skip '"'
	for s.pos < len(s.b) {
		c := s.b[s.pos]
		if c == '"' {
			s.pos++
			return s.b[start:s.pos], escaped, nil
		}
		if c < 0x20 {
			return nil, false, ErrProtocol
		}
		if c == '\\' {
			escaped = true
			s.pos++
			if s.pos >= len(s.b) {
				return nil, false, ErrProtocol
			}
			switch s.b[s.pos] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				s.pos++
			case 'u':
				if s.pos+4 >= len(s.b) {
					return nil, false, ErrProtocol
				}
				if _, ok := parseHex4(s.b[s.pos+1 : s.pos+5]); !ok {
					return nil, false, ErrProtocol
				}
				s.pos += 5
			default:
				return nil, false, ErrProtocol
			}
			continue
		}
		s.pos++
	}
	return nil, false, ErrProtocol
}

func (s *jsonScanner) scanNumber() error {
	start := s.pos
	if s.pos < len(s.b) && s.b[s.pos] == '-' {
		s.pos++
	}
	if s.pos >= len(s.b) {
		return ErrProtocol
	}
	if s.b[s.pos] == '0' {
		s.pos++
	} else if s.b[s.pos] >= '1' && s.b[s.pos] <= '9' {
		for s.pos < len(s.b) && s.b[s.pos] >= '0' && s.b[s.pos] <= '9' {
			s.pos++
		}
	} else {
		return ErrProtocol
	}
	isFloat := false
	if s.pos < len(s.b) && s.b[s.pos] == '.' {
		isFloat = true
		s.pos++
		if s.pos >= len(s.b) || s.b[s.pos] < '0' || s.b[s.pos] > '9' {
			return ErrProtocol
		}
		for s.pos < len(s.b) && s.b[s.pos] >= '0' && s.b[s.pos] <= '9' {
			s.pos++
		}
	}
	if s.pos < len(s.b) && (s.b[s.pos] == 'e' || s.b[s.pos] == 'E') {
		isFloat = true
		s.pos++
		if s.pos < len(s.b) && (s.b[s.pos] == '+' || s.b[s.pos] == '-') {
			s.pos++
		}
		if s.pos >= len(s.b) || s.b[s.pos] < '0' || s.b[s.pos] > '9' {
			return ErrProtocol
		}
		for s.pos < len(s.b) && s.b[s.pos] >= '0' && s.b[s.pos] <= '9' {
			s.pos++
		}
	}
	num := s.b[start:s.pos]
	// Fast path: short integers (<= 15 digits) are always finite.
	if !isFloat && len(num) <= 15 {
		return nil
	}
	f, err := strconv.ParseFloat(string(num), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return fmt.Errorf("%w: nonfinite number", ErrProtocol)
	}
	return nil
}

var (
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
	idType              = reflect.TypeFor[ID]()
	unmarshalerType     = reflect.TypeFor[json.Unmarshaler]()
	marshalerType       = reflect.TypeFor[json.Marshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	structFieldCache    sync.Map // reflect.Type -> *structInfo
)

type fieldSpec struct {
	name      string
	index     []int
	omitEmpty bool
	tagged    bool
	depth     int
}

type structInfo struct {
	byName             map[string]fieldSpec
	byLower            map[string]fieldSpec
	list               []fieldSpec
	hasUnsupportedOpts bool
}

func getStructInfo(t reflect.Type) *structInfo {
	if cached, ok := structFieldCache.Load(t); ok {
		return cached.(*structInfo)
	}
	info := buildStructInfo(t)
	actual, _ := structFieldCache.LoadOrStore(t, info)
	return actual.(*structInfo)
}

func buildStructInfo(root reflect.Type) *structInfo {
	type queueItem struct {
		typ   reflect.Type
		index []int
	}
	type candidate struct {
		spec      fieldSpec
		ambiguous bool
	}

	info := &structInfo{
		byName:  make(map[string]fieldSpec),
		byLower: make(map[string]fieldSpec),
	}
	byName := make(map[string]*candidate)
	var order []string
	current := []queueItem{{typ: root}}
	visited := make(map[reflect.Type]bool)

	for depth := 0; len(current) > 0; depth++ {
		var next []queueItem
		nextVisited := make(map[reflect.Type]bool)
		for _, item := range current {
			if visited[item.typ] {
				continue
			}
			visited[item.typ] = true
			for i := range item.typ.NumField() {
				sf := item.typ.Field(i)
				isUnexported := !sf.IsExported()
				if isUnexported && !sf.Anonymous {
					continue
				}
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, opts, _ := strings.Cut(tag, ",")
				tagged := name != ""
				omitEmpty := false
				if opts != "" {
					for opt := range strings.SplitSeq(opts, ",") {
						switch opt {
						case "omitempty":
							omitEmpty = true
						case "string", "omitzero":
							info.hasUnsupportedOpts = true
						}
					}
				}
				idx := append(append([]int(nil), item.index...), i)
				ft := sf.Type
				if sf.Anonymous && !tagged {
					if ft.Kind() == reflect.Pointer {
						if isUnexported {
							// Match encoding/json: ignore unexported embedded pointer-to-struct.
							continue
						}
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct {
						if !nextVisited[ft] {
							nextVisited[ft] = true
							next = append(next, queueItem{typ: ft, index: idx})
						}
						continue
					}
				}
				if isUnexported {
					continue
				}
				if name == "" {
					name = sf.Name
				}
				spec := fieldSpec{name: name, index: idx, omitEmpty: omitEmpty, tagged: tagged, depth: depth}
				prev, exists := byName[name]
				if !exists {
					byName[name] = &candidate{spec: spec}
					order = append(order, name)
				} else if prev.spec.depth == depth {
					// Same-depth precedence matches encoding/json: tagged beats untagged; tie cancels both.
					if spec.tagged && !prev.spec.tagged {
						prev.spec = spec
						prev.ambiguous = false
					} else if spec.tagged == prev.spec.tagged {
						prev.ambiguous = true
					}
				}
				// Deeper fields never override shallower fields.
			}
		}
		current = next
	}

	lowerCounts := make(map[string]int, len(order))
	for _, name := range order {
		c := byName[name]
		if c.ambiguous {
			continue
		}
		info.byName[name] = c.spec
		info.list = append(info.list, c.spec)
		lower := strings.ToLower(name)
		lowerCounts[lower]++
		if lowerCounts[lower] == 1 {
			info.byLower[lower] = c.spec
		} else {
			delete(info.byLower, lower)
		}
	}
	return info
}

// decode converts an already-parsed JSON tree directly into T with strict unknown-field
// rejection and without marshaling back to JSON bytes.
func decode[T any](v any) (T, error) {
	var out T
	if err := decodeInto(v, reflect.ValueOf(&out).Elem()); err != nil {
		return out, fmt.Errorf("%w: %v", ErrProtocol, err)
	}
	return out, nil
}

func decodeInto(v any, dst reflect.Value) error {
	if _, split := v.(splitUTF16); split {
		return fmt.Errorf("trim splits a surrogate pair")
	}
	t := dst.Type()
	if t == rawMessageType {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		dst.SetBytes(b)
		return nil
	}
	if t == idType {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("invalid durable ID")
		}
		id := ID(s)
		if !id.Valid() {
			return fmt.Errorf("invalid durable ID")
		}
		dst.SetString(s)
		return nil
	}
	if v == nil {
		dst.SetZero()
		return nil
	}
	if t.Kind() == reflect.Pointer {
		elem := reflect.New(t.Elem())
		if err := decodeInto(v, elem.Elem()); err != nil {
			return err
		}
		dst.Set(elem)
		return nil
	}
	if reflect.PointerTo(t).Implements(unmarshalerType) {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return dst.Addr().Interface().(json.Unmarshaler).UnmarshalJSON(b)
	}
	if reflect.PointerTo(t).Implements(textUnmarshalerType) {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("expected string for TextUnmarshaler, got %T", v)
		}
		return dst.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}

	switch t.Kind() {
	case reflect.String:
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("expected string, got %T", v)
		}
		dst.SetString(s)
		return nil
	case reflect.Bool:
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("expected bool, got %T", v)
		}
		dst.SetBool(b)
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var n int64
		switch x := v.(type) {
		case json.Number:
			var err error
			n, err = strconv.ParseInt(string(x), 10, t.Bits())
			if err != nil {
				return err
			}
		case float64:
			if math.IsInf(x, 0) || math.IsNaN(x) || x != math.Trunc(x) || x < -1<<63 || x >= 1<<63 {
				return fmt.Errorf("expected integer")
			}
			n = int64(x)
		case int:
			n = int64(x)
		case int64:
			n = x
		default:
			return fmt.Errorf("expected integer, got %T", v)
		}
		if dst.OverflowInt(n) {
			return fmt.Errorf("integer overflow")
		}
		dst.SetInt(n)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var n uint64
		switch x := v.(type) {
		case json.Number:
			var err error
			n, err = strconv.ParseUint(string(x), 10, t.Bits())
			if err != nil {
				return err
			}
		case float64:
			if math.IsInf(x, 0) || math.IsNaN(x) || x < 0 || x != math.Trunc(x) || x >= 1<<64 {
				return fmt.Errorf("expected unsigned integer")
			}
			n = uint64(x)
		case int:
			if x < 0 {
				return fmt.Errorf("expected unsigned integer")
			}
			n = uint64(x)
		case uint64:
			n = x
		default:
			return fmt.Errorf("expected unsigned integer, got %T", v)
		}
		if dst.OverflowUint(n) {
			return fmt.Errorf("unsigned integer overflow")
		}
		dst.SetUint(n)
		return nil
	case reflect.Float32, reflect.Float64:
		var f float64
		switch x := v.(type) {
		case json.Number:
			var err error
			f, err = strconv.ParseFloat(string(x), t.Bits())
			if err != nil {
				return err
			}
		case float64:
			f = x
		case int:
			f = float64(x)
		default:
			return fmt.Errorf("expected number, got %T", v)
		}
		if math.IsInf(f, 0) || math.IsNaN(f) || dst.OverflowFloat(f) {
			return fmt.Errorf("nonfinite or overflowing float")
		}
		dst.SetFloat(f)
		return nil
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			if _, ok := v.(string); ok {
				b, err := json.Marshal(v)
				if err != nil {
					return err
				}
				return json.Unmarshal(b, dst.Addr().Interface())
			}
		}
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("expected array, got %T", v)
		}
		out := reflect.MakeSlice(t, len(arr), len(arr))
		for i, elem := range arr {
			if err := decodeInto(elem, out.Index(i)); err != nil {
				return err
			}
		}
		dst.Set(out)
		return nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("unsupported map key %s", t.Key())
		}
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object, got %T", v)
		}
		out := reflect.MakeMapWithSize(t, len(m))
		valType := t.Elem()
		for k, elem := range m {
			ev := reflect.New(valType).Elem()
			if err := decodeInto(elem, ev); err != nil {
				return err
			}
			kv := reflect.ValueOf(k).Convert(t.Key())
			out.SetMapIndex(kv, ev)
		}
		dst.Set(out)
		return nil
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object, got %T", v)
		}
		info := getStructInfo(t)
		if info.hasUnsupportedOpts {
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			return dec.Decode(dst.Addr().Interface())
		}
		var seenFields map[string]struct{}
		for k, elem := range m {
			spec, found := info.byName[k]
			if !found {
				spec, found = info.byLower[strings.ToLower(k)]
				if found {
					// If an exact-case key is also present, reject ambiguous case-folded collisions.
					if _, hasExact := m[spec.name]; hasExact {
						return fmt.Errorf("duplicate field %q", k)
					}
					if seenFields == nil {
						seenFields = make(map[string]struct{}, 2)
					}
					if _, dup := seenFields[spec.name]; dup {
						return fmt.Errorf("duplicate field %q", k)
					}
					seenFields[spec.name] = struct{}{}
				}
			}
			if !found {
				return fmt.Errorf("unknown field %q", k)
			}
			if err := decodeInto(elem, fieldByIndexAlloc(dst, spec.index)); err != nil {
				return err
			}
		}
		return nil
	case reflect.Interface:
		if t.NumMethod() == 0 {
			if err := rejectSplitUTF16(v); err != nil {
				return err
			}
			dst.Set(reflect.ValueOf(v))
			return nil
		}
		return fmt.Errorf("unsupported interface %s", t)
	default:
		return fmt.Errorf("unsupported type %s", t)
	}
}

func fieldByIndexAlloc(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

func rejectSplitUTF16(v any) error {
	switch x := v.(type) {
	case splitUTF16:
		return fmt.Errorf("trim splits a surrogate pair")
	case []any:
		for _, elem := range x {
			if err := rejectSplitUTF16(elem); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, elem := range x {
			if err := rejectSplitUTF16(elem); err != nil {
				return err
			}
		}
	}
	return nil
}

// toSchemaValue converts a Go value into the JSON-tree representation expected by
// jsonschema without marshaling and re-parsing. Returns ok=false for custom marshalers,
// json.RawMessage, or invalid UTF-8 strings so the caller can fall back to parseJSON.
func toSchemaValue(v any) (any, bool) {
	if v == nil {
		return nil, true
	}
	return toSchemaReflect(reflect.ValueOf(v))
}

func toSchemaReflect(rv reflect.Value) (any, bool) {
	if !rv.IsValid() {
		return nil, true
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, true
		}
		rv = rv.Elem()
	}
	t := rv.Type()
	if t == rawMessageType || t.Implements(marshalerType) || t.Implements(textMarshalerType) ||
		(rv.CanAddr() && (rv.Addr().Type().Implements(marshalerType) || rv.Addr().Type().Implements(textMarshalerType))) {
		return nil, false
	}
	switch rv.Kind() {
	case reflect.String:
		s := rv.String()
		if !utf8.ValidString(s) {
			return nil, false
		}
		return s, true
	case reflect.Bool:
		return rv.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return json.Number(strconv.FormatInt(rv.Int(), 10)), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return json.Number(strconv.FormatUint(rv.Uint(), 10)), true
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, t.Bits())), true
	case reflect.Slice:
		if rv.IsNil() {
			return nil, true
		}
		if t.Elem().Kind() == reflect.Uint8 {
			return nil, false // []byte encodes as base64 in encoding/json
		}
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			ev, ok := toSchemaReflect(rv.Index(i))
			if !ok {
				return nil, false
			}
			out[i] = ev
		}
		return out, true
	case reflect.Map:
		if rv.IsNil() {
			return nil, true
		}
		if t.Key().Kind() != reflect.String {
			return nil, false
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := iter.Key().String()
			if !utf8.ValidString(k) {
				return nil, false
			}
			ev, ok := toSchemaReflect(iter.Value())
			if !ok {
				return nil, false
			}
			out[k] = ev
		}
		return out, true
	case reflect.Struct:
		info := getStructInfo(t)
		if info.hasUnsupportedOpts {
			return nil, false
		}
		out := make(map[string]any, len(info.list))
		for _, spec := range info.list {
			fv, ok := fieldByIndexRead(rv, spec.index)
			if !ok {
				continue
			}
			if spec.omitEmpty && isEmptyJSONValue(fv) {
				continue
			}
			ev, ok := toSchemaReflect(fv)
			if !ok {
				return nil, false
			}
			out[spec.name] = ev
		}
		return out, true
	default:
		return nil, false
	}
}

func fieldByIndexRead(v reflect.Value, index []int) (reflect.Value, bool) {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, false
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v, true
}

func isEmptyJSONValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

func keys(v any, required ...string) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range required {
		if _, ok := m[key]; !ok {
			return false
		}
	}
	return true
}

func asUint(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil && u <= maxSafe
}
