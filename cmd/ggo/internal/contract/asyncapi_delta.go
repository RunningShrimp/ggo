package contract

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func asyncAPIProblem(path, detail string) ([]DeltaFinding, error) {
	findings := []DeltaFinding{{Kind: DeltaInputProblem, Method: "ASYNCAPI", Path: path, Detail: detail}}
	return findings, fmt.Errorf("%w: %s", ErrInputProblem, detail)
}

// DiffAsyncAPI checks each message from both publisher and consumer perspectives.
func DiffAsyncAPI(oldPath, newPath, root string) ([]DeltaFinding, error) {
	old, cur := &schemaResolver{maxDepth: 32}, &schemaResolver{maxDepth: 32}
	for i, r := range []*schemaResolver{old, cur} {
		if _, _, err := readSnapshot([]string{oldPath, newPath}[i], root, &r.doc); err != nil {
			return nil, err
		}
		version, _ := r.doc["asyncapi"].(string)
		channels := obj(r.doc["channels"])
		if !strings.HasPrefix(version, "3.") || channels == nil {
			return nil, fmt.Errorf("expected AsyncAPI 3.x channels")
		}
		// Treat channels and messages as nested object properties so the shared
		// schema diff detects removed channels, messages, payloads, and headers.
		for _, key := range slices.Sorted(maps.Keys(channels)) {
			channel := channels[key]
			if ref, ok := obj(channel)["$ref"].(string); ok {
				resolved, err := r.resolveComponentMap(ref, "#/components/channels/")
				if err != nil {
					return asyncAPIProblem(key, err.Error())
				}
				channel = resolved
			}
			messages := obj(obj(channel)["messages"])
			resolvedMsgs := make(object, len(messages))
			for _, name := range slices.Sorted(maps.Keys(messages)) {
				val := messages[name]
				if ref, ok := obj(val)["$ref"].(string); ok {
					resolved, err := r.resolveComponentMap(ref, "#/components/messages/")
					if err != nil {
						return asyncAPIProblem(key, fmt.Sprintf("message %s: %v", name, err))
					}
					val = resolved
				}
				fields := object{}
				for _, k := range []string{"payload", "headers"} {
					if v := obj(val)[k]; v != nil {
						fields[k] = v
					}
				}
				resolvedMsgs[name] = object{"properties": fields}
			}
			channels[key] = object{"properties": resolvedMsgs}
		}
		if err := r.validate(channels); err != nil {
			return asyncAPIProblem("", err.Error())
		}
	}
	out := []DeltaFinding{}
	channels := obj(old.doc["channels"])
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		channel := obj(obj(cur.doc["channels"])[name])
		if channel == nil {
			out = append(out, DeltaFinding{Kind: "channel_removed", Method: "ASYNCAPI", Path: name, Detail: "channel removed"})
			continue
		}
		for _, method := range []string{"PUBLISH", "SUBSCRIBE"} {
			fs, err := diffSchemaDeep(
				"messages", old, cur, encoded(channels[name]), encoded(channel),
				method == "SUBSCRIBE", 0, map[visitPair]bool{},
			)
			if err != nil {
				return asyncAPIProblem(name, err.Error())
			}
			for _, f := range fs {
				out = append(out, DeltaFinding{Kind: f.Kind, Method: method, Path: name, Detail: f.Detail})
			}
		}
	}
	return out, nil
}
