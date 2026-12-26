package contract

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	DeltaRouteRemoved          = "route_removed"
	DeltaRouteAddedUnprotected = "route_added_unprotected"
	DeltaResponseFieldRemoved  = "response_field_removed"
	DeltaRequiredParamAdded    = "required_param_added"
	DeltaErrorCodeRemoved      = "error_code_removed"
	DeltaPermWidened           = "perm_widened"
	DeltaPermTightened         = "perm_tightened"
	DeltaSchemeChanged         = "scheme_changed"
	DeltaInputProblem          = "input_problem"
)

var ErrInputProblem = errors.New("contract delta: input problems present")

type DeltaFinding struct {
	Kind   string `json:"kind"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

func Diff(oldPath, newPath, root string) ([]DeltaFinding, error) {
	opt := LoadOptions{Root: root, AllowIncompleteAuth: true}
	oldDoc, _, _, err := Load(oldPath, opt)
	if err != nil {
		return nil, err
	}
	newDoc, _, _, err := Load(newPath, opt)
	if err != nil {
		return nil, err
	}
	out, problem := []DeltaFinding{}, false
	add := func(k, m, p, d string) {
		out = append(out, DeltaFinding{Kind: k, Method: m, Path: p, Detail: d})
		problem = problem || k == DeltaInputProblem
	}
	for p, oldOps := range oldDoc.Ops {
		for m, o := range oldOps {
			if n, ok := newDoc.Ops[p][m]; !ok {
				add(DeltaRouteRemoved, m, p, "route removed")
			} else {
				compareOp(m, p, o, n, oldDoc, newDoc, add)
			}
		}
	}
	for p, newOps := range newDoc.Ops {
		for m, n := range newOps {
			if _, ok := oldDoc.Ops[p][m]; ok {
				continue
			}
			if scheme, _, ok := Security(n.Security); !ok {
				add(DeltaInputProblem, m, p, "new route missing/ambiguous security")
			} else if scheme != "" && newDoc.Components.SecuritySchemes != nil {
				if _, declared := newDoc.Components.SecuritySchemes[scheme]; !declared {
					add(DeltaInputProblem, m, p, fmt.Sprintf("new route undeclared scheme %q", scheme))
				}
			} else if scheme == "" {
				add(DeltaRouteAddedUnprotected, m, p, "new route without auth")
			}
		}
	}
	if oldDoc.SourceDigest != "" && oldDoc.SourceDigest == newDoc.SourceDigest && len(out) > 0 {
		add(DeltaInputProblem, "", "", fmt.Sprintf("x-source-digest unchanged (%q) with drift", oldDoc.SourceDigest))
	}
	slices.SortFunc(out, func(a, b DeltaFinding) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Detail, b.Detail))
	})
	if problem {
		return out, ErrInputProblem
	}
	return out, nil
}

func compareOp(m, p string, o, n Operation, oldDoc, newDoc *Snapshot, add func(string, string, string, string)) {
	os, op, ook := Security(o.Security)
	ns, np, nok := Security(n.Security)
	_, oHas := oldDoc.Components.SecuritySchemes[os]
	_, nHas := newDoc.Components.SecuritySchemes[ns]
	if !ook || (os != "" && oldDoc.Components.SecuritySchemes != nil && !oHas) {
		add(DeltaInputProblem, m, p, "baseline security invalid")
		ook = false
	}
	if !nok || (ns != "" && newDoc.Components.SecuritySchemes != nil && !nHas) {
		add(DeltaInputProblem, m, p, "candidate security invalid")
		nok = false
	}
	switch {
	case !ook || !nok:
	case os != "" && ns == "":
		add(DeltaPermWidened, m, p, "authentication removed")
	case os == "" && ns != "":
		add(DeltaPermTightened, m, p, "authentication added")
	case os != "":
		if os != ns {
			add(DeltaSchemeChanged, m, p, fmt.Sprintf("scheme %q vs %q", os, ns))
		}
		if rem := missing(op, np); len(rem) > 0 {
			add(DeltaPermWidened, m, p, "permissions removed: "+strings.Join(rem, ", "))
		}
		if ins := missing(np, op); len(ins) > 0 {
			add(DeltaPermTightened, m, p, "permissions added: "+strings.Join(ins, ", "))
		}
	}
	for code, oRaw := range o.Responses {
		nRaw, ok := n.Responses[code]
		if !ok {
			add(DeltaErrorCodeRemoved, m, p, "response "+code+" removed")
			continue
		}
		var ob, nb struct {
			Codes   []string `json:"x-error-codes"`
			Content map[string]struct{ Schema json.RawMessage }
		}
		if json.Unmarshal(oRaw, &ob) != nil || json.Unmarshal(nRaw, &nb) != nil {
			add(DeltaInputProblem, m, p, "invalid response "+code)
			continue
		}
		for _, ec := range missing(ob.Codes, nb.Codes) {
			add(DeltaErrorCodeRemoved, m, p, "response "+code+" code "+ec+" removed")
		}
		for ct, oc := range ob.Content {
			nc, ok := nb.Content[ct]
			if !ok {
				add(DeltaResponseFieldRemoved, m, p, "response "+code+" content-type "+ct+" removed")
				continue
			}
			for _, f := range diffSchema("", oc.Schema, nc.Schema, false) {
				add(DeltaResponseFieldRemoved, m, p, "response "+code+" removed "+f)
			}
		}
	}
	if n.RequestBody != nil && n.RequestBody.Required && (o.RequestBody == nil || !o.RequestBody.Required) {
		add(DeltaRequiredParamAdded, m, p, "request body became required")
	}
	if o.RequestBody != nil && n.RequestBody != nil {
		if o.RequestBody.Required && !n.RequestBody.Required {
			add(DeltaInputProblem, m, p, "requestBody.required flipped true to false")
		}
		for ct, oc := range o.RequestBody.Content {
			if nc, ok := n.RequestBody.Content[ct]; ok {
				for _, f := range diffSchema("", oc.Schema, nc.Schema, true) {
					add(DeltaRequiredParamAdded, m, p, "request field "+f+" required")
				}
			}
		}
	}
	oldReq := map[string]bool{}
	for _, prm := range o.Parameters {
		oldReq[prm.In+":"+prm.Name] = prm.Required
	}
	for _, np := range n.Parameters {
		if np.Required && !oldReq[np.In+":"+np.Name] {
			add(DeltaRequiredParamAdded, m, p, "parameter "+np.Name+" required")
		}
	}
}

func diffSchema(prefix string, oRaw, nRaw json.RawMessage, reqOnly bool) []string {
	var o, n struct {
		Properties map[string]json.RawMessage
		Items      json.RawMessage
		Required   []string
	}
	if json.Unmarshal(oRaw, &o) != nil || json.Unmarshal(nRaw, &n) != nil {
		return nil
	}
	join := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "." + k
	}
	var out []string
	if reqOnly {
		for _, k := range missing(n.Required, o.Required) {
			out = append(out, join(k))
		}
	}
	for k, ov := range o.Properties {
		if nv, ok := n.Properties[k]; !ok {
			if !reqOnly {
				out = append(out, join(k))
			}
		} else {
			out = append(out, diffSchema(join(k), ov, nv, reqOnly)...)
		}
	}
	if len(o.Items) > 0 {
		if len(n.Items) > 0 {
			out = append(out, diffSchema(prefix+"[]", o.Items, n.Items, reqOnly)...)
		} else if !reqOnly {
			out = append(out, prefix+"[]")
		}
	}
	return out
}

func missing(have, want []string) []string {
	out := slices.DeleteFunc(slices.Clone(have), func(v string) bool { return slices.Contains(want, v) })
	slices.Sort(out)
	return out
}
