package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
)

func main() {
	core := copySchema("../protocol/v1/core.schema.json", "internal/core.schema.json")
	copyHello(core)
	copySchema("../protocol/v1/intro.schema.json", "internal/intro.schema.json")
	copySchema("../protocol/v1/thread-directory.schema.json", "internal/thread-directory.schema.json")
	copySchema("../protocol/v1/images.schema.json", "internal/images.schema.json")
}

func copySchema(source, target string) []byte {
	data, err := os.ReadFile(source)
	if err != nil {
		log.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		log.Fatal(err)
	}
	compact.WriteByte('\n')
	if err := os.WriteFile(target, compact.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	return data
}

// A draft TUI or status probe only needs hello from the core protocol. Keep
// the enclosing constraints and all branches that can match that method.
func copyHello(core []byte) {
	type object = map[string]any
	var doc object
	decoder := json.NewDecoder(bytes.NewReader(core))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		log.Fatal(err)
	}
	defs := doc["$defs"].(object)
	delete(doc, "$ref") // the top-level frame union isn't used by the SDK
	hello := object{"token": defs["token"], "capName": defs["capName"], "extensionMethod": defs["extensionMethod"]}
	for _, key := range []string{"request", "success"} {
		envelope := defs[key].(object)
		var branches []any
		for _, branch := range envelope["oneOf"].([]any) {
			method := branch.(object)["properties"].(object)["method"].(object)
			if value, fixed := method["const"]; !fixed || value == "hello" {
				branches = append(branches, branch)
			}
		}
		envelope["oneOf"] = branches
		hello[key] = envelope
	}
	doc["$defs"] = hello
	data, err := json.Marshal(doc)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("internal/hello.schema.json", append(data, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
}
