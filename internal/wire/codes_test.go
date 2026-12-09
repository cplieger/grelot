package wire

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

func TestCodesAreTheCatalogSet(t *testing.T) {
	want := []errcode.Code{
		"agent_only", "already_open", "draft", "holds_work",
		"leases_pending", "name_held", "not_sender", "not_whole_minutes", "person_reserved", "replay_pending",
		"retract_window_closed", "task_thread",
	}
	if got := slices.Sorted(maps.Keys(codes)); !slices.Equal(got, want) {
		t.Fatalf("codes = %v, want %v", got, want)
	}
	for code := range codes {
		if !code.Valid() {
			t.Errorf("code %q is outside errcode's grammar", code)
		}
	}
}

func TestCodeStatuses(t *testing.T) {
	want := map[errcode.Code]int{
		codeDraft: http.StatusConflict, codeAlreadyOpen: http.StatusConflict,
		CodeNotWholeMinutes: http.StatusBadRequest, codeAgentOnly: http.StatusBadRequest,
		codePersonReserved: http.StatusForbidden,
		CodeLeasesPending:  http.StatusServiceUnavailable, CodeReplayPending: http.StatusServiceUnavailable,
		CodeNameHeld: http.StatusConflict, CodeRetractClosed: http.StatusConflict,
		CodeNotSender: http.StatusForbidden, CodeTaskThread: http.StatusConflict,
	}
	for code, status := range want {
		spec := codes[code]
		if spec.Status != status {
			t.Errorf("%s: status %d, want %d", code, spec.Status, status)
		}
		if !spec.NoEffect {
			t.Errorf("%s: NoEffect false, but every grelot refusal changes nothing", code)
		}
	}
}

func TestAddCodesFillsTheCatalog(t *testing.T) {
	c := httpwire.NewCatalog()
	if err := AddCodes(c); err != nil {
		t.Fatalf("AddCodes: %v", err)
	}
	for code := range ruleCodes {
		if got, ok := c.Lookup(httpserver.ErrorCode(code)); !ok || got.Status != http.StatusConflict {
			t.Errorf("catalog %s = %+v, %v; want a 409", code, got, ok)
		}
	}
	for code, spec := range codes {
		got, ok := c.Lookup(httpserver.ErrorCode(code))
		if !ok || got != (httpserver.CodeSpec{Remediation: spec.Remediation, Status: spec.Status, NoEffect: spec.NoEffect}) {
			t.Errorf("catalog %s = %+v, %v; want %+v", code, got, ok, spec)
		}
	}
	if err := AddCodes(c); err == nil {
		t.Error("a second AddCodes on one catalog was accepted")
	}
}

func TestRuleCodesAreTheRuleRefusals(t *testing.T) {
	want := []errcode.Code{"closed", "cycle", "not_owner", "taken", "transition"}
	if got := slices.Sorted(maps.Keys(ruleCodes)); !slices.Equal(got, want) {
		t.Fatalf("ruleCodes = %v, want %v", got, want)
	}
	for code, spec := range ruleCodes {
		if _, dup := codes[code]; dup || !code.Valid() || !spec.NoEffect {
			t.Errorf("rule code %q: duplicated, outside the grammar or not NoEffect", code)
		}
	}
}

func TestGrelotFieldCodesHaveCatalogCodes(t *testing.T) {
	for _, code := range []string{FieldNotWholeMinutes, FieldPersonReserved, FieldAgentOnly} {
		if _, ok := codes[errcode.Code(code)]; !ok {
			t.Errorf("field code %q has no catalog code of the same name", code)
		}
	}
}
