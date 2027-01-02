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

// ErrInputProblem signals unresolved references or malformed input in a contract diff.
var ErrInputProblem = errors.New("contract delta: input problems present")

// DeltaFinding describes a single breaking change or input problem between two specs.
type DeltaFinding struct {
	Kind   string `json:"kind"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

// Diff compares two OpenAPI 3.1.0 snapshots confined under root.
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
	for _, doc := range []*Snapshot{oldDoc, newDoc} {
		doc.resolver.maxDepth = 32
		if err := decodeObject(doc.Raw, &doc.resolver.doc); err != nil {
			return nil, err
		}
		if err := doc.resolver.validate(doc.resolver.doc); err != nil {
			add(DeltaInputProblem, "", "", err.Error())
			return out, ErrInputProblem
		}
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
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Method, b.Method),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Detail, b.Detail),
		)
	})
	if problem {
		return out, ErrInputProblem
	}
	return out, nil
}

type response struct {
	Codes   []string `json:"x-error-codes"`
	Content map[string]struct{ Schema json.RawMessage }
}

func resolveRequestBody(res *schemaResolver, rb *RequestBody) (*RequestBody, error) {
	if rb == nil || rb.Ref == "" {
		return rb, nil
	}
	target, err := res.resolveComponentMap(rb.Ref, "#/components/requestBodies/")
	if err != nil {
		return nil, err
	}
	var out RequestBody
	if err := decodeObject(encoded(target), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func resolveParameters(res *schemaResolver, params []Parameter) ([]Parameter, []error) {
	out := make([]Parameter, 0, len(params))
	var errs []error
	for _, param := range params {
		if param.Ref == "" {
			out = append(out, param)
			continue
		}
		target, err := res.resolveComponentMap(param.Ref, "#/components/parameters/")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var resolved Parameter
		if err := decodeObject(encoded(target), &resolved); err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, resolved)
	}
	return out, errs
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
	compare := func(prefix string, a, b json.RawMessage, request bool) {
		findings, err := diffSchemaDeep(prefix, &oldDoc.resolver, &newDoc.resolver, a, b, request, 0, map[visitPair]bool{})
		if err != nil {
			add(DeltaInputProblem, m, p, prefix+": "+err.Error())
			return
		}
		for _, f := range findings {
			add(f.Kind, m, p, f.Detail)
		}
	}
	for code, oRaw := range o.Responses {
		nRaw, ok := n.Responses[code]
		if !ok {
			add(DeltaErrorCodeRemoved, m, p, "response "+code+" removed")
			continue
		}
		oResolved, err := oldDoc.resolver.resolveRawRef(oRaw, "#/components/responses/")
		if err != nil {
			add(DeltaInputProblem, m, p, "response "+code+": "+err.Error())
			continue
		}
		nResolved, err := newDoc.resolver.resolveRawRef(nRaw, "#/components/responses/")
		if err != nil {
			add(DeltaInputProblem, m, p, "response "+code+": "+err.Error())
			continue
		}
		var ob, nb response
		if json.Unmarshal(oResolved, &ob) != nil || json.Unmarshal(nResolved, &nb) != nil {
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
			compare("response "+code+" "+ct, oc.Schema, nc.Schema, false)
		}
	}
	oBody, err := resolveRequestBody(&oldDoc.resolver, o.RequestBody)
	if err != nil {
		add(DeltaInputProblem, m, p, "requestBody: "+err.Error())
	}
	nBody, err := resolveRequestBody(&newDoc.resolver, n.RequestBody)
	if err != nil {
		add(DeltaInputProblem, m, p, "requestBody: "+err.Error())
	}
	if nBody != nil && nBody.Required && (oBody == nil || !oBody.Required) {
		add(DeltaRequiredParamAdded, m, p, "request body became required")
	}
	if oBody != nil {
		for ct, oc := range oBody.Content {
			if nBody != nil {
				if nc, ok := nBody.Content[ct]; ok {
					compare("request "+ct, oc.Schema, nc.Schema, true)
					continue
				}
			}
			add(DeltaContentTypeRemoved, m, p, "request content-type "+ct+" removed")
		}
	}
	oldParams, errs := resolveParameters(&oldDoc.resolver, o.Parameters)
	for _, err := range errs {
		add(DeltaInputProblem, m, p, "parameter: "+err.Error())
	}
	newParams, errs := resolveParameters(&newDoc.resolver, n.Parameters)
	for _, err := range errs {
		add(DeltaInputProblem, m, p, "parameter: "+err.Error())
	}
	for _, np := range newParams {
		required := np.Required
		for _, op := range oldParams {
			if op.In == np.In && op.Name == np.Name {
				required = required && !op.Required
				compare("parameter "+np.Name, op.Schema, np.Schema, true)
				break
			}
		}
		if required {
			add(DeltaRequiredParamAdded, m, p, "parameter "+np.Name+" required")
		}
	}
}

func missing(have, want []string) []string {
	out := slices.DeleteFunc(slices.Clone(have), func(v string) bool { return slices.Contains(want, v) })
	slices.Sort(out)
	return out
}
