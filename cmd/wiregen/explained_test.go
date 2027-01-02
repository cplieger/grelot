//go:build linux

package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// "What a caller has to know stands in the description": each field of a call is
// explained with the call, with an area or with what holds for every call.
func TestFields_areExplained(t *testing.T) {
	c, end, err := empty(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	table, _, err := server.Table(c)
	if err != nil {
		t.Fatal(err)
	}
	everywhere := server.About
	for _, a := range table.Areas {
		everywhere += a.Description
	}
	unexplained := func(of string, body reflect.Type, texts string) {
		for name := range fields(body, map[string]bool{}, map[reflect.Type]bool{}) {
			if !strings.Contains(texts, "`"+name+"`") {
				t.Errorf("%s: nothing says what `%s` means", of, name)
			}
		}
	}
	for i := range table.Endpoints {
		e := &table.Endpoints[i]
		for _, body := range []reflect.Type{e.Query, e.Request, e.Response} {
			unexplained(e.Name, body, everywhere+e.Description)
		}
	}
	unexplained("a refusal", reflect.TypeFor[wire.Facts](), server.About)
}

// fields adds the names of all fields of the bodies in wire that are in a type.
func fields(of reflect.Type, all map[string]bool, seen map[reflect.Type]bool) map[string]bool {
	for of != nil && (of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice) {
		of = of.Elem()
	}
	if of == nil || of.Kind() != reflect.Struct || seen[of] {
		return all
	}
	seen[of] = true
	ours := of.PkgPath() == reflect.TypeFor[wire.Facts]().PkgPath() || of.PkgPath() == reflect.TypeFor[store.Keeping]().PkgPath()
	for f := range of.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); ours && name != "" {
			all[name] = true
		}
		if f.IsExported() {
			fields(f.Type, all, seen)
		}
	}
	return all
}
