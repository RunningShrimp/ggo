package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func workspaceFixture(t *testing.T, modules map[string]string) string {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	dir := t.TempDir()
	work := "go 1.26.0\n\nuse (\n"
	for sub, path := range modules {
		writeAdapterFile(t, dir, filepath.Join(sub, "go.mod"), "module "+path+"\n\ngo 1.26.0\n")
		work += "\t./" + sub + "\n"
	}
	writeAdapterFile(t, dir, "go.work", work+")\n")
	return dir
}

func TestMapWorkspace_CrossServiceEdges(t *testing.T) {
	mods := map[string]string{"order": "shop.test/order", "api": "shop.test/api", "edge": "shop.test/edge", "notify": "shop.test/notify", "framework": "github.com/RunningShrimp/ggo", "grpc": "google.golang.org/grpc"}
	dir := workspaceFixture(t, mods)
	for path, code := range map[string]string{
		"framework/core/spi/spi.go": `package spi
import "context"
type Message struct{Topic string}
type Publisher interface{ Publish(context.Context,Message) error }
type Subscriber interface{ Subscribe(context.Context,string,func(context.Context,Message)error) error }
`,
		"framework/core/httpx/httpx.go": `package httpx
func Get(server any,path string,handler any, opts ...any){}
func Public() any {return nil}
type Failure struct{Status int;Code string}
func Errors(errs ...Failure) any {return nil}
`,
		"framework/kit/client/client.go": `package client
type Selector struct{}
func (*Selector) Select(ctx any,key string){}
func (*Selector) Snapshot(ctx any,key string){}
type GRPCResolverTarget struct{ Service string }
func WithResolverTarget(t GRPCResolverTarget){}
`,
		"framework/contrib/transport/grpc/grpc.go": `package grpc
func WithMethodPolicy(procedure string,policy any){}
`,
		"framework/contrib/transport/connect/connect.go": `package connect
func WithProcedurePolicy(procedure string,policy any){}
`,
		"api/orders.pb.go": `package api
const GetMethod="/shop.Orders/Get"
const PayProcedure="/shop.Orders/Pay"
const Event="orders."+"paid"
func RegisterOrdersServer(reg,impl any){}
func NewOrdersClient(conn any) any {return nil}
`,
		"api/ordersconnect/client.go": `package ordersconnect
func NewOrdersClient(c any,url string) any{return nil}
func NewOrdersHandler(impl any) any{return nil}
`,
		"grpc/client.go": `package grpc
type ClientConn struct{}
func (*ClientConn) Invoke(ctx any,method string,args ...any){}
func (*ClientConn) NewStream(ctx any,desc any,method string,args ...any){}
`,
		"order/logic/place.go": `package logic
import ("shop.test/api";"github.com/RunningShrimp/ggo/core/spi";"context")
func Place(ctx context.Context,p spi.Publisher, topic string) {
 p.Publish(ctx,spi.Message{Topic:api.Event})
 p.Publish(ctx,spi.Message{Topic:topic})
}
`,
		"order/server.go": `package order
import (
 "shop.test/api"
 "shop.test/api/ordersconnect"
 _ "shop.test/order/logic"
 "github.com/RunningShrimp/ggo/core/httpx"
 g "github.com/RunningShrimp/ggo/contrib/transport/grpc"
 c "github.com/RunningShrimp/ggo/contrib/transport/connect"
)
func serve(){
 httpx.Get(nil,"/orders",nil,httpx.Public(),httpx.Errors(httpx.Failure{Status:409,Code:"conflict"}))
 api.RegisterOrdersServer(nil,nil)
 ordersconnect.NewOrdersHandler(nil)
 g.WithMethodPolicy(api.GetMethod,nil)
 c.WithProcedurePolicy(api.PayProcedure,nil)
}
`,
		"edge/client.go": `package edge
import (
 "shop.test/api"
 "shop.test/api/ordersconnect"
 "github.com/RunningShrimp/ggo/kit/client"
 "google.golang.org/grpc"
 "net/http"
)
func call(s *client.Selector, conn *grpc.ClientConn, name string) {
 const key="order"
 http.Get("https://order:8080/orders")
 http.Header{}.Get("X-Order")
 http.DefaultClient.Get("https://order/v1")
 s.Select(nil,key)
 s.Snapshot(nil,name)
 client.WithResolverTarget(client.GRPCResolverTarget{Service:key})
 api.NewOrdersClient(conn)
 conn.Invoke(nil,api.GetMethod)
 conn.NewStream(nil,nil,api.GetMethod)
 ordersconnect.NewOrdersClient(nil,"http://order")
}
`,
		"notify/subscribe.go": `package notify
import ("github.com/RunningShrimp/ggo/core/spi";"shop.test/api")
func listen(s spi.Subscriber,topic string) {
 s.Subscribe(nil,api.Event,nil)
 s.Subscribe(nil,topic,nil)
}
type fake struct{}
func (fake) Subscribe(x any, topic string, fn any) {}
func irrelevant() {fake{}.Subscribe(nil,"noise",nil)}
`,
	} {
		writeAdapterFile(t, dir, path, code)
	}
	var rep struct {
		Services []struct {
			Module string
			HTTP   []struct {
				Path   string
				Errors []struct {
					Status int
					Code   string
				}
			}
			GRPC, Connect, Subscribes, Publishes, Clients []string
		}
		Edges []struct {
			From, To, Target, Kind, File, Incomplete string
			Line                                     int
		}
		Impact map[string][]string
	}
	var rc int
	runMap := func() string {
		return captureStdout(t, func() {
			rc = run([]string{"map", "--workspace", "--root=" + filepath.Join(dir, "order", "logic"), "--compact"})
		})
	}
	out := runMap()
	if rc != 0 || json.Unmarshal([]byte(out), &rep) != nil || len(rep.Services) != len(mods) {
		t.Fatalf("map rc=%d services=%d: %s", rc, len(rep.Services), out)
	}
	if again := runMap(); rc != 0 || again != out {
		t.Fatalf("workspace map changed between runs:\n%s\n%s", out, again)
	}
	for _, s := range rep.Services {
		switch s.Module {
		case mods["order"]:
			if len(s.HTTP) != 1 || s.HTTP[0].Path != "/orders" || len(s.HTTP[0].Errors) != 1 || s.HTTP[0].Errors[0].Status != 409 || s.HTTP[0].Errors[0].Code != "conflict" || !slices.Contains(s.GRPC, "/shop.Orders/Get") || !slices.Contains(s.Connect, "/shop.Orders/Pay") || !slices.Equal(s.Publishes, []string{"orders.paid"}) {
				t.Errorf("order node %#v", s)
			}
		case mods["notify"]:
			if !slices.Equal(s.Subscribes, []string{"orders.paid"}) {
				t.Errorf("notify %#v", s)
			}
		case mods["edge"]:
			if !slices.Contains(s.Clients, "order") || !slices.Contains(s.Clients, "/shop.Orders/Get") {
				t.Errorf("edge %#v", s)
			}
		}
	}
	counts := map[string]int{}
	for _, e := range rep.Edges {
		if e.Line == 0 || !filepath.IsLocal(e.File) {
			t.Errorf("unlocated edge %#v", e)
		}
		if e.Incomplete == "dynamic target" && e.Kind == "mq" && e.From == "" && e.To == mods["notify"] && e.Target == "" {
			counts["dynamic subscription"]++
		} else if e.Incomplete != "" {
			if e.Incomplete != "dynamic target" || e.To != "" || e.Target != "" {
				t.Errorf("guessed dynamic target %#v", e)
			}
			counts["dynamic "+e.Kind]++
		} else if e.From == mods["edge"] && e.To == mods["order"] && strings.HasPrefix(e.File, "edge/") {
			counts[e.Kind]++
		} else if e.Kind == "mq" && e.From == mods["order"] && e.To == mods["notify"] && e.Target == "orders.paid" && e.File == "order/logic/place.go" {
			counts["mq"]++
		} else {
			t.Errorf("unexpected edge %#v", e)
		}
	}
	for kind, want := range map[string]int{"http": 3, "grpc": 4, "connect": 1, "mq": 1, "dynamic mq": 1, "dynamic subscription": 1, "dynamic http": 1} {
		if counts[kind] != want {
			t.Errorf("%s: got %d, want %d, edges=%#v", kind, counts[kind], want, rep.Edges)
		}
	}
	for origin, want := range map[string][]string{
		"/shop.Orders/Pay":      {"shop.test/edge"},
		"GET /orders":           {"shop.test/edge"},
		"shop.test/api":         {"shop.test/order", "shop.test/edge", "shop.test/notify"},
		"shop.test/order/logic": {"shop.test/edge", "shop.test/notify", "orders.paid"},
		"shop.test/order":       {"shop.test/edge", "shop.test/notify", "orders.paid"},
		"orders.paid":           {"shop.test/notify"},
		"/shop.Orders/Get":      {"shop.test/edge"},
	} {
		got := rep.Impact[origin]
		if !slices.IsSorted(got) || slices.Contains(got, origin) {
			t.Errorf("unexpected impact %q:%v", origin, got)
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("%s should impact %s, got %v", origin, name, got)
			}
		}
	}
}

func TestCheckWorkspace_MultiModuleDiff(t *testing.T) {
	mods := map[string]string{".": "fleet.test/root", "consumer": "fleet.test/consumer", "shared": "fleet.test/shared", "unrelated": "fleet.test/unrelated"}
	dir := workspaceFixture(t, mods)
	for sub := range mods {
		code := "package app\n"
		if sub == "consumer" {
			writeAdapterFile(t, dir, "consumer/go.mod", "module fleet.test/consumer\n\ngo 1.26.0\n\nrequire fleet.test/shared v0.0.0\n")
			code += "import _ \"fleet.test/shared\"\n"
		}
		writeAdapterFile(t, dir, filepath.Join(sub, "app.go"), code+"func init(){}\n")
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=ggo", "-c", "user.email=ggo@example.test", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	writeAdapterFile(t, dir, "shared/app.go", "package app\nfunc init(){ println(1) }\n")
	for mode, want := range map[string][]string{"diff": {"fleet.test/consumer", "fleet.test/shared"}, "audit": {"fleet.test/consumer", "fleet.test/root", "fleet.test/shared", "fleet.test/unrelated"}} {
		var rc int
		out := captureStdout(t, func() {
			rc = run([]string{"check", "--mode=" + mode, "--workspace", "--format=json", "--root=" + filepath.Join(dir, "shared")})
		})
		var rep struct {
			Violations []struct{ Rule, Module string }
		}
		if rc != 1 || json.Unmarshal([]byte(out), &rep) != nil {
			t.Fatalf("%s rc=%d, %s", mode, rc, out)
		}
		var found []string
		for _, v := range rep.Violations {
			if v.Rule != "GGO003" {
				t.Fatalf("unexpected diagnostic %s", out)
			}
			found = append(found, v.Module)
		}
		slices.Sort(found)
		if !slices.Equal(found, want) {
			t.Fatalf("%s: want %v, got %v (%s)", mode, want, found, out)
		}
	}
}

func TestMapWorkspace_AmbiguousServiceName(t *testing.T) {
	dir := workspaceFixture(t, map[string]string{"one": "a.test/order", "two": "b.test/order", "caller": "c.test/caller"})
	for _, name := range []string{"one", "two"} {
		writeAdapterFile(t, dir, name+"/server.go", "package order\n")
	}
	writeAdapterFile(t, dir, "caller/http.go", `package caller
import "net/http"
func call() { http.Get("http://order/orders") }
`)
	var rc int
	out := captureStdout(t, func() { rc = run([]string{"map", "--workspace", "--root=" + dir}) })
	var rep struct {
		Edges []struct{ From, To, Incomplete, Target string }
	}
	if rc != 0 || json.Unmarshal([]byte(out), &rep) != nil || len(rep.Edges) != 1 || rep.Edges[0].To != "" || rep.Edges[0].Incomplete == "" || rep.Edges[0].Target != "order" {
		t.Fatalf("ambiguous service guessed rc=%d %s", rc, out)
	}
}
