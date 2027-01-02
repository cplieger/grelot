package jsonfile_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/jsonfile"
)

type part struct {
	Name string        `json:"name"`
	Hold time.Duration `json:"hold"`
}

type file struct {
	part
	Token string            `json:"token"`
	Names map[string]string `json:"names"`
	Parts []part            `json:"parts"`
}

func TestDecode(t *testing.T) {
	var f file
	if err := jsonfile.Decode([]byte("\ufeff"+`{"name": "a", "token": "k", "parts": [{"name": "b", "hold": "1m30s"}]}`), &f); err != nil {
		t.Fatal(err)
	}
	if f.Name != "a" || f.Token != "k" || len(f.Parts) != 1 || f.Parts[0].Hold != 90*time.Second {
		t.Errorf("read %+v", f)
	}
}

// "An unknown field is refused with its name", and a mistake never repeats what stands in the
// file: that can be a key.
func TestDecode_refuses(t *testing.T) {
	for in, want := range map[string]string{
		`{"tokn": "secret-word"}`:                         "tokn is no field",
		`{"Token": "secret-word"}`:                        "Token is no field",
		`{"parts": [{"name": "b"}, {"nam": "x"}]}`:        "parts[1].nam is no field",
		`{"token": "secret-word", "token": "x"}`:          "token stands there twice",
		`{"token": ["secret-word"]}`:                      "token holds something else than what belongs there",
		`{"parts": [{"hold": "secret-word"}]}`:            "parts[0].hold holds something else than what belongs there",
		`{"parts": [{"hold": 5}]}`:                        "parts[0].hold holds something else than what belongs there",
		"{\n  \"name\": \"a\",\n  \"token\": secret-word": "line 3 is not JSON",
		"server: x\ntoken: secret-word\n":                 "line 1 is not JSON",
		"":                                                "line 1 is not JSON",
		`{"name": "a"} {}`:                                "line 1 is not JSON",
		`[]`:                                              "the file holds something else than what belongs there",
	} {
		var f file
		err := jsonfile.Decode([]byte(in), &f)
		if err == nil || err.Error() != want {
			t.Errorf("Decode(%s) = %v, want %s", in, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "secret-word") {
			t.Errorf("the error repeats what stands in the file: %v", err)
		}
	}
}

func TestKeys(t *testing.T) {
	keys := jsonfile.Keys([]byte(`{"a": "", "b": null, "c": {"d": 1}}`))
	if !keys["a"] || keys["b"] || !keys["c"] || keys["d"] {
		t.Errorf("Keys() = %v, want a and c", keys)
	}
}
