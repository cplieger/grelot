//go:build linux

package main_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The monitoring asks by a name once the person has saved it, at once and after a start too, and no key of a machine saves one. The
// server never takes away the way that the person came by.
func TestReach(t *testing.T) {
	r := start(t, "")
	const path = "/api/signin/reach"
	asks := func(r *running) int {
		t.Helper()
		q, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.ops+"/metrics", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		q.Host = "grelot"
		resp, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if is := r.register("ann").wrong(); len(is) > 0 {
		t.Errorf("a home that calls it by its number has done nothing wrong, and the list says %v", is)
	}
	if got := asks(r); got/100 != 4 {
		t.Errorf("by a name that nobody gave it, it answers %d", got)
	}
	var stored struct {
		Tag string `json:"tag"`
	}
	read := func() string {
		t.Helper()
		if err := json.Unmarshal(r.asPerson("GET", path, nil).body, &stored); err != nil {
			t.Fatal(err)
		}
		return stored.Tag
	}
	value := func(proxy, name string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"value":{"trusted_proxies":[%s],"certificate_path":"","key_path":"","monitoring_names":[%s]}}`, proxy, name))
	}
	if got, err := (agent{r: r}).send(t.Context(), "PUT", path, value("", `"grelot"`), ifMatch(read())); err != nil || got.status != http.StatusForbidden && got.status != http.StatusUnauthorized {
		t.Errorf("a key saves it: %d %s, %v", got.status, got.body, err)
	}
	if got := r.asPerson("PUT", path, value(`"127.0.0.1"`, ""), ifMatch(read())); got.status/100 != 4 || !strings.Contains(string(got.body), "reach_shuts_this_page") {
		t.Errorf("a proxy at the address of the person is answered %d %s", got.status, got.body)
	}
	if got := r.asPerson("PUT", path, value("", `"grelot"`), ifMatch(read())); got.status != http.StatusOK {
		t.Fatalf("the person saves it: %d %s", got.status, got.body)
	}
	if got := asks(r); got != http.StatusOK {
		t.Errorf("by its name it answers %d", got)
	}
	r.stop()
	if got := asks(start(t, r.dir)); got != http.StatusOK {
		t.Errorf("by its name it answers %d after a start", got)
	}
}
