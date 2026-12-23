package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Every row's cap holds the longest request its types take, as
// encoding/json writes it compact: each string at its bound of <, which it
// escapes to six bytes, or at its longest value its own grammar takes,
// each list at its count bound, and the longest timestamp Go writes.
func TestEveryRowTakesItsLargestRequest(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range tb.Endpoints {
		if ep.Request == nil {
			continue
		}
		b, err := json.Marshal(largest(ep.Request).Interface())
		if err != nil {
			t.Fatalf("%s: %v", ep.Name, err)
		}
		if len(b) > ep.MaxBody {
			t.Errorf("%s: its largest request is %d bytes, over its cap of %d", ep.Name, len(b), ep.MaxBody)
		}
	}
}

// latest is the longest timestamp Go's encoder writes: nine fractional
// digits and a two-part zone offset, 35 bytes.
var latest = time.Date(9999, 12, 31, 23, 59, 59, 999_999_999, time.FixedZone("", -(23*3600+59*60)))

// grammarValue is the longest value of a text type whose UnmarshalText
// refuses a plain run of <, each one its grammar takes.
func grammarValue(t reflect.Type, n int) (string, bool) {
	const hash = "0123456789abcdef0123456789abcdef"
	switch t {
	case reflect.TypeFor[wire.WorkPath]():
		return "/" + strings.Repeat("<", n-1), true
	case reflect.TypeFor[wire.PlaceHash]():
		return hash, true
	case reflect.TypeFor[wire.MachineID]():
		return wire.MachineMachineID + ":" + hash, true
	}
	return "", false
}

// largest is the longest value of t its bound methods and grammars let a
// client send.
func largest(t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	z := v.Interface()
	switch t.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(largest(t.Elem()))
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(latest))
			return v
		}
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() && f.Tag.Get("json") != "-" {
				v.Field(i).Set(largest(f.Type))
			}
		}
	case reflect.Slice:
		_, n := z.(interface{ Count() (lo, hi int) }).Count()
		s := reflect.MakeSlice(t, n, n)
		for i := range n {
			s.Index(i).Set(largest(t.Elem()))
		}
		v.Set(s)
	case reflect.String:
		if e, ok := z.(interface{ Values() []string }); ok {
			for _, s := range e.Values() {
				if len(s) > v.Len() {
					v.SetString(s)
				}
			}
			return v
		}
		_, n := z.(interface{ Bytes() (lo, hi int) }).Bytes()
		v.SetString(strings.Repeat("<", n))
		if u, ok := reflect.TypeAssert[interface{ UnmarshalText([]byte) error }](v.Addr()); ok && u.UnmarshalText([]byte(v.String())) != nil {
			s, known := grammarValue(t, n)
			if !known || u.UnmarshalText([]byte(s)) != nil {
				panic("no largest legal value of " + t.String())
			}
			v.SetString(s)
		}
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(math.MinInt64)
	default:
		panic("no largest value of " + t.String())
	}
	return v
}

func TestBodyBytesRefusesAnUnboundedMember(t *testing.T) {
	type loose struct {
		S string `json:"s"`
	}
	for name, typ := range map[string]reflect.Type{
		"a plain string": reflect.TypeFor[loose](),
		"a list with no Count": reflect.TypeFor[struct {
			L []wire.Name `json:"l"`
		}](),
		"a nested struct's plain string": reflect.TypeFor[struct {
			Inner *loose `json:"inner"`
		}](),
		"an embedded struct's plain string": reflect.TypeFor[struct {
			wire.Checkout
			loose
		}](),
	} {
		if n, err := bodyBytes(typ); err == nil {
			t.Errorf("%s answered %d bytes, want an error", name, n)
		}
	}
}

// fullPaths are n distinct canonical paths at the full path bound, every
// byte after the slash one JSON escapes.
func fullPaths(n int, tag string) []string {
	paths := make([]string, n)
	for i := range paths {
		paths[i] = "/" + strings.Repeat("<", wire.MaxPathBytes-1-len(tag)-3) + tag + fmt.Sprintf("%03d", i)
	}
	return paths
}

// fullWhere is a where at every bound: a machine, an environment and the
// most checkouts a where carries.
func fullWhere() map[string]any {
	const hash = "0123456789abcdef0123456789abcdef"
	var checkouts []map[string]any
	for _, repo := range fullPaths(16, "r") {
		checkouts = append(checkouts, map[string]any{"repo": repo, "id": hash, "remote": hash})
	}
	return map[string]any{"machine": wire.MachineMachineID + ":" + hash, "environment": hash, "checkouts": checkouts}
}

// The largest legal register, identity update and revive, sent compact
// through the binder, each fit their row's cap and run: no request inside
// the declared bounds is refused as too large. The register's cap stays
// under 512 KiB, so an agent key's request costs no more to read.
func TestProductTakesItsLargestIdentityRequests(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	ps := newProductServerAt(t, func() time.Time { return time.Unix(0, clock.Load()) }).people(t)
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	caps := map[string]int{}
	for _, ep := range tb.Endpoints {
		caps[ep.Name] = ep.MaxBody
	}
	if caps["identities.register"] > 512<<10 {
		t.Errorf("the register cap is %d bytes, over 512 KiB", caps["identities.register"])
	}
	name := strings.Repeat("m", wire.MaxNameBytes)
	desc := strings.Repeat("<", wire.MaxTextBytes)
	paths := fullPaths(16, "p")
	fits := func(row string, body any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > caps[row] {
			t.Errorf("%s: the largest legal request is %d bytes, over its cap of %d", row, len(b), caps[row])
		}
	}
	register := map[string]any{"name": name, "description": desc, "paths": paths, "where": fullWhere()}
	fits("identities.register", register)
	rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k3", "test:s-max", register))
	if rec.Code != http.StatusCreated {
		t.Fatalf("the largest register answered %d %.200s, want 201", rec.Code, rec.Body)
	}
	largest := decode[IdentityRow](t, rec)
	if largest.Description != desc || len(largest.Paths) != len(paths) {
		t.Errorf("the register stored a %d-byte description and %d paths, want %d and %d", len(largest.Description), len(largest.Paths), len(desc), len(paths))
	}
	update := map[string]any{"name": name, "description": desc, "paths": paths, "ttl_ms": wire.MaxTTLMS, "where": fullWhere()}
	fits("me.update", update)
	if rec := ps.serve(req(t, http.MethodPost, "/api/me/update", "key k3", "test:s-max", update)); rec.Code != http.StatusOK {
		t.Errorf("the largest identity update answered %d %.200s, want 200", rec.Code, rec.Body)
	}
	asleep := strings.Repeat("n", wire.MaxNameBytes)
	rec = ps.serve(req(t, http.MethodPost, "/api/register", "key k3", "test:s-old", map[string]any{"name": asleep, "where": fullWhere()}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("the register to revive answered %d %.200s, want 201", rec.Code, rec.Body)
	}
	asleepRow := decode[IdentityRow](t, rec)
	dormant := asleepRow.ID
	inRange := func(id wire.IdentityID) bool { return id >= 1 && id <= wire.MaxID }
	if !inRange(largest.ID) || !inRange(dormant) || dormant == largest.ID || string(asleepRow.Name) != asleep {
		t.Fatalf("the register to revive answered identity %d %q, want a new id 1 to %d beside %d and the name sent", dormant, asleepRow.Name, int64(wire.MaxID), largest.ID)
	}
	clock.Add(int64(2 * time.Hour))
	revive := map[string]any{"name": asleep, "ttl_ms": wire.MaxTTLMS, "where": fullWhere()}
	fits("identities.revive", revive)
	rec = ps.serve(req(t, http.MethodPost, "/api/revive", "key k3", "test:s-next", revive))
	if got := decode[ReviveAnswer](t, rec); rec.Code != http.StatusOK || got.Identity.ID != dormant || string(got.Identity.Name) != asleep || !got.Moved {
		t.Errorf("the largest revive of a dormant identity answered %d %.200s, want 200 moving identity %d to the new session", rec.Code, rec.Body, dormant)
	}
	leaseEnd := time.Unix(0, clock.Load()).Add(wire.MaxTTLMS * time.Millisecond)
	read := ps.serve(req(t, http.MethodGet, "/api/me", "key k3", "test:s-next", nil))
	me := decode[MeAnswer](t, read)
	if read.Code != http.StatusOK || me.State != store.StateLive || me.Identity == nil || me.Identity.ID != dormant || string(me.Identity.Name) != asleep || me.LeaseEnd == nil || !me.LeaseEnd.Equal(leaseEnd) {
		t.Errorf("after the revive the new session reads %+v, want identity %d live to %v", me, dormant, leaseEnd)
	}
	read = ps.serve(req(t, http.MethodGet, "/api/me", "key k3", "test:s-old", nil))
	if me := decode[MeAnswer](t, read); read.Code != http.StatusOK || me.State != store.StateNone || me.Identity != nil {
		t.Errorf("after the revive the old session reads %d %+v, want 200 with state none", read.Code, me)
	}
	for field, body := range map[string]map[string]any{
		"paths":           {"name": "seventeen", "paths": fullPaths(17, "q")},
		"where.checkouts": {"name": "seventeen", "where": map[string]any{"checkouts": fullWhere()["checkouts"].([]map[string]any)[:16:16]}},
	} {
		if field == "where.checkouts" {
			body["where"].(map[string]any)["checkouts"] = append(body["where"].(map[string]any)["checkouts"].([]map[string]any), map[string]any{"repo": "/seventeenth", "id": strings.Repeat("0", 32), "remote": strings.Repeat("0", 32)})
		}
		env := envelope(t, ps.serve(req(t, http.MethodPost, "/api/register", "key k3", "test:s-17", body)))
		if env.Code != codeInvalidBody || !hasField(env, field, errcode.FieldRange) {
			t.Errorf("a register of 17 %s answered %+v, want invalid_body naming %s", field, env, field)
		}
	}
}

// A project takes its largest legal create and update, every member at
// its bound, and keeps the paths it was sent.
func TestProductProjectTakesItsLargestRequests(t *testing.T) {
	ps := newProductServer(t).people(t)
	title := strings.Repeat("<", wire.MaxTitleBytes)
	outcome := strings.Repeat("<", wire.MaxTextBytes)
	paths := fullPaths(16, "a")
	rec := ps.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": title, "outcome": outcome, "paths": paths})
	if rec.Code != http.StatusCreated {
		t.Fatalf("the largest project create answered %d %.200s, want 201", rec.Code, rec.Body)
	}
	row := decode[ProjectRow](t, rec)
	if !slices.Equal(textsAs[string](row.Paths), paths) {
		t.Errorf("the project holds %d paths, want the %d sent", len(row.Paths), len(paths))
	}
	moved := fullPaths(16, "b")
	rec = ps.update(t, asAda, "/api/projects/"+strconv.FormatInt(int64(row.ID), 10)+"/update", row.Tag, map[string]any{"name": title, "outcome": outcome, "paths": moved})
	if rec.Code != http.StatusOK {
		t.Fatalf("the largest project update answered %d %.200s, want 200", rec.Code, rec.Body)
	}
	if got := decode[ProjectRow](t, rec); !slices.Equal(textsAs[string](got.Paths), moved) {
		t.Errorf("the update stored %d paths, want the %d sent", len(got.Paths), len(moved))
	}
	over := map[string]any{"name": "wide", "paths": fullPaths(17, "c")}
	if env := envelope(t, ps.call(t, asAda, http.MethodPost, "/api/projects", over)); env.Code != codeInvalidBody || !hasField(env, "paths", errcode.FieldRange) {
		t.Errorf("a project of one path more answered %+v, want invalid_body naming paths", env)
	}
}
