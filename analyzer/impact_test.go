package analyzer

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func impactRoot(t *testing.T) string {
	t.Helper()
	// testdata/impactmod is a standalone fixture module outside the root go.work.
	t.Setenv("GOWORK", "off")
	root, err := filepath.Abs(filepath.Join("testdata", "impactmod"))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// dedentPatch strips the leading tabs the raw-string literals inherit from
// their indentation in this table, without touching content after the marker.
func dedentPatch(s string) string {
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		ls[i] = strings.TrimLeft(l, "\t")
	}
	return strings.Join(ls, "\n")
}

// eqS compares string slices while treating nil and empty as equal.
func eqS(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func TestChangeImpact(t *testing.T) {
	root := impactRoot(t)
	cases := []struct {
		name    string
		patch   string
		files   []string
		decls   []string
		points  []string // METHOD pattern handler, sorted as reported
		chained bool     // every reported endpoint carries a reference chain
		tests   []string
		unknown []string
		note    string
	}{
		{
			name: "request field change hits create endpoint",
			patch: `--- a/model.go
			+++ b/model.go
			@@ -6 +6 @@
			-	Qty int
			+	Qty int
			+	Note string
			`,
			files:   []string{"model.go"},
			decls:   []string{"impactmod.OrderReq"},
			points:  []string{"POST /orders impactmod.createOrder"},
			chained: true,
			tests:   []string{"TestCreateOrder", "TestRoutes"},
		},
		{
			name: "response field change hits read endpoints",
			patch: `--- a/model.go
			+++ b/model.go
			@@ -12 +12 @@
			-	Qty int
			+	Qty int
			`,
			files:   []string{"model.go"},
			decls:   []string{"impactmod.OrderView"},
			points:  []string{"GET /orders impactmod.listOrders", "GET /orders/{id} impactmod.getOrder", "POST /orders impactmod.createOrder"},
			chained: true,
			tests:   []string{"TestCreateOrder", "TestGetOrder", "TestListOrders", "TestRoutes"},
		},
		{
			name: "permission option edit is a direct registration hit",
			patch: `--- a/routes.go
			+++ b/routes.go
			@@ -23 +23 @@
			-	r.Post("/orders", s.createOrder, RequirePerm("orders:create"))
			+	r.Post("/orders", s.createOrder, RequirePerm("orders:create", "orders:audit"))
			`,
			files:  []string{"routes.go"},
			decls:  []string{"impactmod.RegisterRoutes"},
			points: []string{"POST /orders impactmod.createOrder"},
			tests:  []string{"TestRoutes"},
		},
		{
			name: "error code helper hits pay and cancel",
			patch: `--- a/service.go
			+++ b/service.go
			@@ -49 +49 @@
			-	return code
			+	return strings.ToUpper(code)
			`,
			files:   []string{"service.go"},
			decls:   []string{"impactmod.errCodeState"},
			points:  []string{"POST /orders/{id}/cancel impactmod.cancelOrder", "POST /orders/{id}/pay impactmod.payOrder"},
			chained: true,
			tests:   []string{"TestCancelOrder", "TestPayOrder", "TestRoutes"},
		},
		{
			name: "ownership check misses the independent listing path",
			patch: `--- a/service.go
			+++ b/service.go
			@@ -5 +5 @@
			-	return owner == caller
			+	return owner == caller || caller == "root"
			`,
			files:   []string{"service.go"},
			decls:   []string{"impactmod.canAccess"},
			points:  []string{"GET /orders/{id} impactmod.getOrder", "POST /orders/{id}/cancel impactmod.cancelOrder", "POST /orders/{id}/pay impactmod.payOrder"},
			chained: true,
			tests:   []string{"TestCancelOrder", "TestGetOrder", "TestPayOrder", "TestRoutes"},
		},
		{
			name: "payment handler body hits only pay",
			patch: `--- a/service.go
			+++ b/service.go
			@@ -37 +37 @@
			-	return errCodeState("paid")
			+	return errCodeState("paid-ok")
			`,
			files:   []string{"service.go"},
			decls:   []string{"impactmod.payOrder"},
			points:  []string{"POST /orders/{id}/pay impactmod.payOrder"},
			chained: true,
			tests:   []string{"TestPayOrder", "TestRoutes"},
		},
		{
			name: "cancellation handler body hits only cancel",
			patch: `--- a/service.go
			+++ b/service.go
			@@ -44 +44 @@
			-	return errCodeState("cancelled")
			+	return errCodeState("cancelled-ok")
			`,
			files:   []string{"service.go"},
			decls:   []string{"impactmod.cancelOrder"},
			points:  []string{"POST /orders/{id}/cancel impactmod.cancelOrder"},
			chained: true,
			tests:   []string{"TestCancelOrder", "TestRoutes"},
		},
		{
			name: "comment-only edit traces nothing",
			patch: `--- a/routes.go
			+++ b/routes.go
			@@ -1 +1,3 @@
			 package impactmod
			+
			+// deliberate comment-only edit for the impact fixture.
			`,
			files: []string{"routes.go"},
			note:  "no function/type/constant declaration is touched by the hunks",
		},
		{
			name: "dynamic registration reports unknown reason",
			patch: `--- a/dynamic.go
			+++ b/dynamic.go
			@@ -6 +6 @@
			-	return "dynamic"
			+	return "dynamic-v2"
			`,
			files:   []string{"dynamic.go"},
			decls:   []string{"impactmod.dynamicHandler"},
			tests:   []string{"TestDynamic", "TestRoutes"},
			unknown: []string{"GET /dynamic"},
		},
		{
			name: "interface dispatch reports unknown reason",
			patch: `--- a/dynamic.go
			+++ b/dynamic.go
			@@ -18 +18 @@
			-	return "refund:" + id
			+	return "refund-v2:" + id
			`,
			files:   []string{"dynamic.go"},
			decls:   []string{"impactmod.Refund"},
			tests:   []string{"TestRefundDispatch"},
			unknown: []string{"impactmod.Refund"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := AnalyzeChangeImpact(ImpactOptions{Root: root, Patch: dedentPatch(tc.patch)})
			if err != nil {
				t.Fatalf("analyze: %v", err)
			}
			if !eqS(rep.ChangedFiles, tc.files) {
				t.Fatalf("files = %v, want %v", rep.ChangedFiles, tc.files)
			}
			if !eqS(rep.ChangedDecls, tc.decls) {
				t.Fatalf("decls = %v, want %v", rep.ChangedDecls, tc.decls)
			}
			var gotPoints []string
			for _, ep := range rep.Endpoints {
				gotPoints = append(gotPoints, ep.Method+" "+ep.Pattern+" "+ep.Handler)
				if (ep.Chain != "") != tc.chained {
					t.Fatalf("endpoint %s %s chain %q, want chained=%v", ep.Method, ep.Pattern, ep.Chain, tc.chained)
				}
			}
			if !eqS(gotPoints, tc.points) {
				t.Fatalf("endpoints = %v, want %v", gotPoints, tc.points)
			}
			var gotTests []string
			for _, ts := range rep.Tests {
				gotTests = append(gotTests, ts.Name)
			}
			if !eqS(gotTests, tc.tests) {
				t.Fatalf("tests = %v, want %v", gotTests, tc.tests)
			}
			var gotUnknown []string
			for _, uk := range rep.Unknown {
				gotUnknown = append(gotUnknown, uk.Symbol)
			}
			if !eqS(gotUnknown, tc.unknown) {
				t.Fatalf("unknown = %v, want %v", gotUnknown, tc.unknown)
			}
			if tc.note != "" && !strings.Contains(strings.Join(rep.Notes, "\n"), tc.note) {
				t.Fatalf("notes %v, want marker %q", rep.Notes, tc.note)
			}
		})
	}
}

func TestChangeImpactNoHunks(t *testing.T) {
	rep, err := AnalyzeChangeImpact(ImpactOptions{Root: impactRoot(t), Patch: ""})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Notes, "\n"), "no hunks") {
		t.Fatalf("notes = %v, want no-hunks marker", rep.Notes)
	}
	if len(rep.Endpoints) != 0 || len(rep.ChangedFiles) != 0 {
		t.Fatalf("empty patch produced %+v", rep)
	}
}
