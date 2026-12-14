package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Delta finding kinds for the R3 cross-version contract comparison
// (docs/roadmap-phase-5.md R3 section). Input problems refuse a pass
// verdict instead of guessing: unknown or missing values are never
// reported as compatible.
const (
	DeltaRouteRemoved         = "route_removed"
	DeltaResponseFieldRemoved = "response_field_removed"
	DeltaRequiredParamAdded   = "required_param_added"
	DeltaErrorCodeRemoved     = "error_code_removed"
	DeltaPermWidened          = "perm_widened"
	DeltaPermTightened        = "perm_tightened"
	DeltaSchemeChanged        = "scheme_changed"
	DeltaInputProblem         = "input_problem"
)

// ErrInputProblem marks snapshot inputs the engine refuses to certify.
var ErrInputProblem = errors.New("contract delta: input problems present; refusing pass verdict")

// DeltaFinding is one classified difference between two snapshots, keyed
// by method plus full path.
type DeltaFinding struct {
	Kind   string `json:"kind"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

type deltaSnapshot struct {
	OpenAPI      string                        `json:"openapi"`
	SourceDigest string                        `json:"x-source-digest,omitempty"`
	Paths        map[string]map[string]deltaOp `json:"paths"`
}

type deltaOp struct {
	Security    *[]map[string][]string     `json:"security"`
	Responses   map[string]json.RawMessage `json:"responses"`
	RequestBody *deltaRequestBody          `json:"requestBody"`
	Parameters  []deltaParameter           `json:"parameters"`
}

type deltaRequestBody struct {
	Required bool `json:"required"`
	Content  map[string]struct {
		Schema struct {
			Required []string `json:"required"`
		} `json:"schema"`
	} `json:"content"`
}

type deltaParameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
}

func loadDeltaSnapshot(path string, start time.Time) (*deltaSnapshot, error) {
	if err := checkDeadline(start); err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxSnapshotBytes {
		return nil, fmt.Errorf("snapshot %s exceeds %d byte limit", path, maxSnapshotBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := checkDeadline(start); err != nil {
		return nil, err
	}
	var doc deltaSnapshot
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", path, err)
	}
	if doc.OpenAPI != openAPIVersion {
		return nil, fmt.Errorf("snapshot %s declares openapi %q; only %s accepted", path, doc.OpenAPI, openAPIVersion)
	}
	if doc.Paths == nil {
		return nil, fmt.Errorf("snapshot %s has no paths object", path)
	}
	return &doc, nil
}

// deltaClaims extracts the single security claim of an operation.
// ok is false for missing declarations, empty claims (protected with no
// credential mapping) and ambiguous multi-claim operations; those are
// input problems, never guesses.
func deltaClaims(sec *[]map[string][]string) (scheme string, perms []string, ok bool) {
	if sec == nil || len(*sec) != 1 {
		return "", nil, false
	}
	claim := (*sec)[0]
	if len(claim) != 1 {
		return "", nil, false
	}
	for name, ps := range claim {
		return name, ps, true
	}
	return "", nil, false
}

func deltaIsPublic(sec *[]map[string][]string) bool {
	return sec != nil && len(*sec) == 0
}

// contractDelta compares a baseline snapshot against a candidate snapshot
// and reports caller-visible differences classified by kind. Source digest
// mismatches and protected operations without a declared credential
// mapping return ErrInputProblem: the engine declines to give a pass
// verdict on untrusted inputs.
func contractDelta(oldPath, newPath string) ([]DeltaFinding, error) {
	start := time.Now()
	oldDoc, err := loadDeltaSnapshot(oldPath, start)
	if err != nil {
		return nil, err
	}
	newDoc, err := loadDeltaSnapshot(newPath, start)
	if err != nil {
		return nil, err
	}
	if oldDoc.SourceDigest != "" && newDoc.SourceDigest != "" && oldDoc.SourceDigest != newDoc.SourceDigest {
		return []DeltaFinding{{Kind: DeltaInputProblem, Detail: fmt.Sprintf("x-source-digest mismatch: baseline %q vs candidate %q; refusing comparison", oldDoc.SourceDigest, newDoc.SourceDigest)}}, ErrInputProblem
	}
	var findings []DeltaFinding
	inputProblem := false
	pathSet := map[string]bool{}
	for p := range oldDoc.Paths {
		pathSet[p] = true
	}
	for p := range newDoc.Paths {
		pathSet[p] = true
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		oldOps, hasOld := oldDoc.Paths[p]
		newOps, hasNew := newDoc.Paths[p]
		if !hasOld || !hasNew {
			if !hasNew {
				for m := range oldOps {
					findings = append(findings, DeltaFinding{Kind: DeltaRouteRemoved, Method: strings.ToUpper(m), Path: p, Detail: "route present in baseline only; callers may break"})
				}
			}
			continue
		}
		methodSet := map[string]bool{}
		for m := range oldOps {
			methodSet[m] = true
		}
		for m := range newOps {
			methodSet[m] = true
		}
		methods := make([]string, 0, len(methodSet))
		for m := range methodSet {
			methods = append(methods, m)
		}
		sort.Strings(methods)
		for _, m := range methods {
			o, okOld := oldOps[m]
			n, okNew := newOps[m]
			if !okOld || !okNew {
				if !okNew {
					findings = append(findings, DeltaFinding{Kind: DeltaRouteRemoved, Method: strings.ToUpper(m), Path: p, Detail: "route present in baseline only; callers may break"})
				}
				continue
			}
			fs, problem := deltaCompareOp(strings.ToUpper(m), p, o, n)
			findings = append(findings, fs...)
			inputProblem = inputProblem || problem
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		if findings[i].Method != findings[j].Method {
			return findings[i].Method < findings[j].Method
		}
		return findings[i].Kind < findings[j].Kind
	})
	if inputProblem {
		return findings, ErrInputProblem
	}
	return findings, nil
}

func deltaCompareOp(method, path string, o, n deltaOp) ([]DeltaFinding, bool) {
	var out []DeltaFinding
	problem := false
	oScheme, oPerms, oOK := deltaClaims(o.Security)
	nScheme, nPerms, nOK := deltaClaims(n.Security)
	if !deltaIsPublic(o.Security) && !oOK {
		out = append(out, DeltaFinding{Kind: DeltaInputProblem, Method: method, Path: path, Detail: "baseline operation is protected but declares no credential mapping; refusing to certify"})
		problem = true
	}
	if !deltaIsPublic(n.Security) && !nOK {
		out = append(out, DeltaFinding{Kind: DeltaInputProblem, Method: method, Path: path, Detail: "candidate operation is protected but declares no credential mapping; refusing to certify"})
		problem = true
	}
	if !problem {
		switch {
		case deltaIsPublic(o.Security) && deltaIsPublic(n.Security):
			// both public: no auth delta
		case deltaIsPublic(o.Security) != deltaIsPublic(n.Security):
			if deltaIsPublic(n.Security) {
				out = append(out, DeltaFinding{Kind: DeltaPermWidened, Method: method, Path: path, Detail: "authentication requirement removed: protected in baseline, public in candidate"})
			} else {
				out = append(out, DeltaFinding{Kind: DeltaPermTightened, Method: method, Path: path, Detail: "authentication requirement added: public in baseline, protected in candidate"})
			}
		default:
			if oScheme != nScheme {
				out = append(out, DeltaFinding{Kind: DeltaSchemeChanged, Method: method, Path: path, Detail: fmt.Sprintf("credential scheme %q in baseline vs %q in candidate", oScheme, nScheme)})
			}
			removed := deltaMissing(oPerms, nPerms)
			added := deltaMissing(nPerms, oPerms)
			if len(removed) > 0 {
				out = append(out, DeltaFinding{Kind: DeltaPermWidened, Method: method, Path: path, Detail: "permissions removed: " + strings.Join(removed, ", ")})
			}
			if len(added) > 0 {
				out = append(out, DeltaFinding{Kind: DeltaPermTightened, Method: method, Path: path, Detail: "permissions added: " + strings.Join(added, ", ")})
			}
		}
	}
	for code, oRaw := range o.Responses {
		nRaw, ok := n.Responses[code]
		if !ok {
			out = append(out, DeltaFinding{Kind: DeltaErrorCodeRemoved, Method: method, Path: path, Detail: "declared response " + code + " removed; callers may rely on it"})
			continue
		}
		out = append(out, deltaResponseFields(method, path, code, oRaw, nRaw)...)
	}
	if o.RequestBody != nil && n.RequestBody != nil {
		if o.RequestBody.Required && !n.RequestBody.Required {
			out = append(out, DeltaFinding{Kind: DeltaInputProblem, Method: method, Path: path, Detail: "requestBody.required flipped true to false; contract semantics unclear"})
			problem = true
		}
		if !o.RequestBody.Required && n.RequestBody.Required {
			out = append(out, DeltaFinding{Kind: DeltaRequiredParamAdded, Method: method, Path: path, Detail: "request body became required"})
		}
		for ct, oc := range o.RequestBody.Content {
			nc, ok := n.RequestBody.Content[ct]
			if !ok {
				continue
			}
			for _, f := range deltaMissing(nc.Schema.Required, oc.Schema.Required) {
				out = append(out, DeltaFinding{Kind: DeltaRequiredParamAdded, Method: method, Path: path, Detail: "request field " + f + " is now required (" + ct + ")"})
			}
		}
	}
	oldParams := map[string]deltaParameter{}
	for _, p := range o.Parameters {
		oldParams[p.In+":"+p.Name] = p
	}
	for _, np := range n.Parameters {
		op, ok := oldParams[np.In+":"+np.Name]
		if ok && !op.Required && np.Required {
			out = append(out, DeltaFinding{Kind: DeltaRequiredParamAdded, Method: method, Path: path, Detail: "parameter " + np.Name + " (" + np.In + ") is now required"})
		}
	}
	return out, problem
}

func deltaResponseFields(method, path, code string, oRaw, nRaw json.RawMessage) []DeltaFinding {
	type schemaBody struct {
		Content map[string]struct {
			Schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schema"`
		} `json:"content"`
	}
	var oBody, nBody schemaBody
	if err := json.Unmarshal(oRaw, &oBody); err != nil {
		return []DeltaFinding{{Kind: DeltaInputProblem, Method: method, Path: path, Detail: "baseline response " + code + " is not a valid response object: " + err.Error()}}
	}
	if err := json.Unmarshal(nRaw, &nBody); err != nil {
		return []DeltaFinding{{Kind: DeltaInputProblem, Method: method, Path: path, Detail: "candidate response " + code + " is not a valid response object: " + err.Error()}}
	}
	var out []DeltaFinding
	for ct, oc := range oBody.Content {
		nc, ok := nBody.Content[ct]
		if !ok {
			continue
		}
		for field := range oc.Schema.Properties {
			if _, keep := nc.Schema.Properties[field]; !keep {
				out = append(out, DeltaFinding{Kind: DeltaResponseFieldRemoved, Method: method, Path: path, Detail: "response " + code + " (" + ct + ") no longer declares field " + field})
			}
		}
	}
	return out
}

// deltaMissing returns values in have that are absent from want, sorted.
func deltaMissing(have, want []string) []string {
	wantSet := map[string]bool{}
	for _, v := range want {
		wantSet[v] = true
	}
	var out []string
	for _, v := range have {
		if !wantSet[v] {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// cmdDelta implements the ggo delta subcommand: classified comparison of
// two contract snapshots. Exit 0 no differences, 1 differences or input
// problems, 2 usage or infrastructure error.
func cmdDelta(args []string) int {
	fs := flag.NewFlagSet("delta", flag.ContinueOnError)
	oldFlag := fs.String("old", "", "baseline snapshot path (required)")
	newFlag := fs.String("new", "", "candidate snapshot path (required)")
	format := fs.String("format", "text", "text | json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *oldFlag == "" || *newFlag == "" || (*format != "text" && *format != "json") {
		fmt.Fprintln(os.Stderr, "ggo delta: --old, --new and --format=text|json are required")
		return 2
	}
	findings, err := contractDelta(*oldFlag, *newFlag)
	if err != nil && !errors.Is(err, ErrInputProblem) {
		fmt.Fprintln(os.Stderr, "ggo delta:", err)
		return 2
	}
	if *format == "json" {
		if findings == nil {
			findings = []DeltaFinding{}
		}
		enc, mErr := json.MarshalIndent(map[string]any{
			"tool":     "ggo-delta",
			"old":      *oldFlag,
			"new":      *newFlag,
			"count":    len(findings),
			"findings": findings,
			"refused":  errors.Is(err, ErrInputProblem),
		}, "", "  ")
		if mErr != nil {
			fmt.Fprintln(os.Stderr, "ggo delta:", mErr)
			return 2
		}
		fmt.Println(string(enc))
	} else {
		if len(findings) == 0 {
			fmt.Println("no contract differences")
		}
		for _, f := range findings {
			fmt.Printf("%s %s %s: %s\n", f.Method, f.Path, f.Kind, f.Detail)
		}
	}
	if err != nil || len(findings) > 0 {
		return 1
	}
	return 0
}
