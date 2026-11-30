package seatbelt

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WagnerJust/island/internal/island"
)

func named(t *testing.T, name string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, name) }))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// A re-pointed route is dialled at its new address from the next request
// on, including by a client that kept its connection to the proxy alive.
func TestProxySeamRepointsARoute(t *testing.T) {
	oldUp, newUp := named(t, "old"), named(t, "new")
	p := testProxy(t, map[string]string{"model.test:80": oldUp})
	seam := proxySeam{p}
	r := island.Route{Host: "Model.Test", Port: 80}
	if got := seam.Current(r); got != oldUp {
		t.Fatalf("Current = %q, want %q", got, oldUp)
	}
	c := client(p)
	get := func() string {
		resp, err := c.Get("http://model.test/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := get(); got != "old" {
		t.Fatalf("before: %q", got)
	}
	if err := seam.Recreate(r, newUp); err != nil {
		t.Fatal(err)
	}
	if got := seam.Current(r); got != newUp {
		t.Fatalf("Current after = %q, want %q", got, newUp)
	}
	if got := get(); got != "new" {
		t.Fatalf("after re-pointing, reached %q", got)
	}
	if p.Upstreams()["model.test:80"] != newUp {
		t.Fatalf("Upstreams = %v", p.Upstreams())
	}
	if err := seam.Recreate(island.Route{Host: "other.test", Port: 80}, newUp); err == nil {
		t.Fatal("Recreate added a route")
	}
	if _, ok := p.upstream("other.test:80"); ok {
		t.Fatal("route table grew")
	}
}
