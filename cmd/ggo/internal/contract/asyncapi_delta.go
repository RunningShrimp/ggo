package contract

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// DiffAsyncAPI checks each message from both publisher and consumer perspectives.
func DiffAsyncAPI(oldPath, newPath, root string) ([]DeltaFinding, error) {
	old, cur := &schemaResolver{maxDepth: 32}, &schemaResolver{maxDepth: 32}
	for i, r := range []*schemaResolver{old, cur} {
		if _, _, err := readSnapshot([]string{oldPath, newPath}[i], root, &r.doc); err != nil {
			return nil, err
		}
		version, _ := r.doc["asyncapi"].(string)
		if !strings.HasPrefix(version, "3.") || obj(r.doc["channels"]) == nil {
			return nil, fmt.Errorf("expected AsyncAPI 3.x channels")
		}
		// Treat the two levels of channel data as object properties so the
		// shared diff also detects deleted messages, payloads and headers.
		for key, channel := range obj(r.doc["channels"]) {
			messages := obj(obj(channel)["messages"])
			for name, val := range messages {
				if ref, ok := obj(val)["$ref"].(string); ok {
					id, local := strings.CutPrefix(ref, "#/components/messages/")
					id = strings.ReplaceAll(strings.ReplaceAll(id, "~1", "/"), "~0", "~")
					val = obj(obj(r.doc["components"])["messages"])[id]
					if !local || obj(val) == nil {
						return nil, fmt.Errorf("%w: invalid message reference %q", ErrInputProblem, ref)
					}
				}
				fields := object{}
				for _, k := range []string{"payload", "headers"} {
					if v := obj(val)[k]; v != nil {
						fields[k] = v
					}
				}
				messages[name] = object{"properties": fields}
			}
			obj(r.doc["channels"])[key] = object{"properties": messages}
		}
		if err := r.validate(r.doc["channels"]); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInputProblem, err)
		}
	}
	out := []DeltaFinding{}
	channels := obj(old.doc["channels"])
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		channel := obj(obj(cur.doc["channels"])[name])
		if channel == nil {
			out = append(out, DeltaFinding{"channel_removed", "ASYNCAPI", name, "channel removed"})
			continue
		}
		for _, method := range []string{"PUBLISH", "SUBSCRIBE"} {
			fs, err := diffSchemaDeep("messages", old, cur, encoded(channels[name]), encoded(channel), method == "SUBSCRIBE", 0, map[visitPair]bool{})
			if err != nil {
				return nil, err
			}
			for _, f := range fs {
				out = append(out, DeltaFinding{f.Kind, method, name, f.Detail})
			}
		}
	}
	return out, nil
}
